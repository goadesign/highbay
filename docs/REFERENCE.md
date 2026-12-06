# Highbay Reference

**[← Back to README](../README.md)** · **[← How Highbay Works](HOW_IT_WORKS.md)** · **[← Golden Path Architecture](ARCHITECTURE_PLAYBOOK.md)**

---

This page is for a user or an agent who needs one exact contract: a command,
an operation, who may call it, what it returns and how it refuses.
[How Highbay Works](HOW_IT_WORKS.md) explains the journey step by step.

## Terminology at a Glance

| Term | Meaning |
| :--- | :--- |
| **The user** | The person who describes the goal to the Architect. Only the user answers Decisions, agrees to a change, starts a build, approves a result and requests a merge, in the Studio. |
| **The Studio** | The page the server serves to the user's browser at `/views`: the Studio bar, the **Flows**, **System (C4)** and **Design Doc** views, the Team rail and its drawers. See [Views page](#views-page). |
| **The server** | The project's Highbay server: one per project folder, started by the Architect's first Highbay call or by `highbay`. It keeps the Change Cards, builds, verification runs and approvals, and it serves the operations below over HTTP and MCP. |
| **Herdr Core** | The local terminal runtime. Highbay uses `hc` to run the agents and displays their terminals in the browser. |
| **Chorus** | The local service that carries messages between you and the agents. `chorus watch` waits for the agent's next message. |
| **The Architect** (`guide`) | The agent the user talks to. It drafts and revises the design and proposes and revises Change Cards. Credentials, roles and operation tables name it `guide`. |
| **The Skeptic** (`skeptic`) | An independent, read-only reviewer. When the Architect proposes or revises a change to a system, the Skeptic reads the evaluated design and submits review notes (`submit_design_review`). Highbay prefers an agent of a different family than the Architect's for it. |
| **A Builder** (`builder`) | An agent that implements one service's hand-written code for a build, one *slice* at a time, on that slice's branch `highbay/build-<n>-<service_key>`. A build runs from zero to four Builders at once. A Builder also tries prompt wording on a live target and asks the server to verify the build's assembled commit. |
| **The Tester** (`test_writer`) | The agent that writes one scenario test per finished flow in the system's `eval/` module, in its own working copy, and reports when they are finished. |
| **System** | One repository that holds one or more services, each under `services/<svc>/`. A system with one service is still a system. |
| **Story** | A description, in the system's Go design, of what the system does, written with the [Story language](../story/README.md). |
| **Area** | A group of business rules inside one service. A Story declares it with `Area` and places it in a service with `InContainer`. |
| **Flow** | One causal path through a Story. It starts with one `Trigger` (shown as **Trigger** in the Studio), continues with `Happens` steps (**What happens**) and `Reaction` steps (**Reaction**), linked by `After` and `When`, and may declare `Branch`es. A flow is *finished* when it has exactly one trigger, at least one trunk step marked `AsOutcome()`, every `Branch` non-empty with its own outcome, and every step reachable from the trigger through `After` and `When`. Each finished flow requires one test. Declared Decisions do not make a flow unfinished. |
| **Example** | A concrete case declared on a flow with `Example`: its `Input`, optional `StepValue`s, the `Expect`ed outcome and its `Kind` (`deterministic` or `model_judged`). |
| **Decision** | An open choice pinned to a flow or a step with `Decision`. Each option declares the structural change it makes (such as `AddsContainer` or `AddsCall`) or `NoStructuralChange()`. The user answers it in the Studio, bound to the revision they saw ([`answer_decision`](#answer_decision)). |
| **Review note** | A finding the Skeptic submitted (`skeptic_findings`). A `needs_decision` note blocks agreement until a Decision that addresses it is settled or the user dismisses it with a reason; a note whose target changed since the review no longer blocks. |
| **Change Card** | The saved record of one change: the request, the Architect's summary, examples, preserved behaviors, the design and Story it was made from, the user's Decision answers, review notes and any approval. |
| **`request_revision`** | The SHA-256 hex digest of a Change Card's content, including its design source and Story. Previews, builds, verification runs and approvals name the revision they are for, so editing the agreed answers or examples, or adopting another revision, leaves them attached to the earlier revision. |
| **Agreed revision** | The confirmed revision of a change, the one *in force* (`in_force: true` on builds and assignments). It stays in force while the Architect's proposed revision waits beside it. |
| **Proposed revision** | A revision the Architect saved beside an agreed change. The user adopts or declines it in the Studio. |
| **Design evaluation** | Highbay's evaluation of the design's four parts together: the Goa, Goa-AI and Pulse contracts, the C4 model in `diagram/`, the Story flows, and the design doc in `docs/design/`. Its outcome is `succeeded`, `succeeded_with_diagnostics` or `failed`; see [Design evaluation](#design-evaluation). |
| **Build** | The user's decision to build one agreed revision as the project's one open build (numbered `n`, with `taking` state `building`, `passed`, `merged` or `dropped`). It saves that revision's Story, design and confirmed examples, commits the **base commit**, gives each affected service a slice, and gives the Builders and the Tester their assignments. |
| **Base commit** | `highbay/base-<n>-g<k>`: the agreed design plus the code Highbay generates from it, for build `n` at generation `k`. A build starts at generation `g0`; a dependency update that every slice shares commits the next generation. |
| **Slice** | One affected service's share of a build: the hand-written files under `services/<service_key>/` that one Builder implements on `highbay/build-<n>-<service_key>`. |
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
| **macOS or Linux** | Highbay runs the code the agents write (the design at each refresh, candidate builds, the candidate service, test listing, and the test program) as ordinary processes with your file and network access. Verification gives the Tester's accepted test program only `PATH`, `TMPDIR` and `HIGHBAY_BUILD_TOOLS_DIR`, the folder where `highbay up -protobuf` and `highbay up -temporal` install pinned tools; a live target also gives it a target key and a model gateway, without provider settings (see [`verify_change`](#verify_change) and [`start_live_target`](#start_live_target)). With stored verification settings, the operator's evaluator receives provider settings. Running as you, these programs can still read keys your other programs hold. `check_project` runs the project's tests in Linux containers (see **Docker** below). | — |
| **Go 1.27.3 or later** | `highbay` is a Go program, and the project's checks use Go. Highbay runs Goa with each module's own versions, so no `goa` binary is needed. | [go.dev/dl](https://go.dev/dl/) |
| **Highbay** | The `highbay` command. | [Install](../README.md#install) lists Homebrew, npm, shell, and Go installation. |
| **Herdr Core 0.1.22 or later** (`hc`) | Runs the agents' interactive terminals. | `highbay up` verifies and installs it if needed. |
| **Chorus 1.2.0 or later** | Carries project messages and handles the guarded wake for an agent's terminal. | Installed by Homebrew or npm with Highbay. `highbay up` installs it if needed. |
| **A coding agent** | The Architect helps you design a change. One installed agent family can fill every role; when another family is installed, Highbay prefers it for the Skeptic (other than the Architect's) and for the Tester (other than the Builder's). | Run `highbay up` to register Highbay with installed clients. |
| **Git 2.45 or newer**, with a name and address | Startup requires support for `--no-lazy-fetch`, so Highbay's Git reads do not download missing objects. Every build needs the project in a Git repository with a first commit and a Git name and address, with or without stored verification settings, and so does verification, which needs the build. Without stored verification settings, live targets need the repository too. Highbay records accepted tests, and any uncommitted files a working copy holds when it joins a new build, as commits under your Git identity. | Install Git 2.45 or newer on `PATH`; `git config --global user.name …` and `user.email …` configure its identity. |
| **Docker** (Docker Desktop, or another local engine on a `unix://` socket) | `check_project` and `update_dependencies` run Go in Linux containers. The first check pulls `golang:1.27.3`. | [docker.com](https://www.docker.com/) |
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
roles without opening a session, [`highbay stop`](#highbay-and-highbay-stop) to stop
only this folder's project server, and [`highbay down`](#highbay-down) to shut down
all running Highbay project servers along with shared Chorus and Herdr Core.
The [team API](#team-supervision) exposes installed agent options and accepts
explicit launch choices.

## Commands

`highbay help`, `highbay -h` and `highbay --help` print the command list to standard
output and exit 0. `highbay help <command>` and `highbay <command> -h` print that
command's flags to standard error and exit 0. Every command refuses
unexpected positional arguments: `highbay stop` with `highbay: stop takes no
arguments`, `highbay verification` and `highbay promotion` with their usage line
(`highbay: usage: highbay verification set <file> | show | remove`), and the
others with `highbay: unexpected arguments [...]`. An unknown command, such as
`highbay build`, answers `highbay: unknown command "build"; run "highbay help" to
list the commands`.

<a id="hbay-up"></a>
### `highbay up`

Run once after installing Highbay. It checks Go, Git, and Docker and installs
missing or incompatible Herdr Core and Chorus with your permission. In a
terminal, press Enter to accept the `[Y/n]` prompt. In a non-interactive
session, run `highbay up --yes` to authorize installation. Homebrew manages
updates for formulae it distributes (such as Chorus). Standalone companion
downloads verify the publisher's release checksums (and macOS Developer ID
signature for Herdr Core) before replacing an executable.

The command then runs [`highbay setup -global`](#highbay-setup--global) and starts
the companion services. Run `highbay` in a project folder to open the workspace.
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
| `HIGHBAY_NO_DEPS=1` | Skip dependency checks and installation. |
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
[`highbay up`](#highbay-up). To stop only the current folder's project server
while leaving other projects and shared services running, use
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

When the project server is running, the command waits for it to report the
approved version. The browser's **Update & Restart** button also targets
the displayed release. The page waits for the restarted server and offers
**Reload** when new assets are ready. You can finish editing before reloading.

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

Initialization, ping and tool/resource discovery work without creating
project state or starting a server. An Architect's first tool call or resource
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
worker role; any other folder connects as the Architect. Binding requires a running server, a matching
role registration and a readable credential; it does not check whether the
role currently has an active assignment. Assignment tools enforce their own
build requirements. A binding failure never starts a server or falls back
to Architect access.

<a id="highbay-serve"></a>
<a id="hbay-and-hbay-stop"></a>
### `highbay` and `highbay stop`

Run `highbay` in a project folder to start or attach to its server and open a
fresh Studio session. It prints the folder and server address after opening the
browser. The first start also prints
`Started a Highbay project for this folder. Moving or renaming this folder starts a new project.`
The first message to the Architect starts one when needed. See [team operations](#team-supervision).
If opening the page fails, the command reports `open project views: …` and
the server stays running.

<a id="model-provider-settings"></a>

**Model provider settings.** Once the server answers for the project,
`highbay` hands it the request settings of each model provider whose key is set
in the current shell ([`hand_over_model_settings`](#hand_over_model_settings)).
It prints one line with the settings' names, for example

```text
Model settings held by the project server: ANTHROPIC_API_KEY, ANTHROPIC_BASE_URL (from this shell); not sent: ANTHROPIC_ADMIN_KEY. Live targets use anthropic/claude-sonnet-4-6; change it on the views page. highbay stop makes the project server forget them.
```

A shell without a key sends nothing and keeps what an earlier `highbay` handed
over, marked `(from an earlier highbay)`. A family variable without its key is
named as not sent, such as `ANTHROPIC_BASE_URL (ANTHROPIC_API_KEY is not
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

A shell started with such a command flag counts as running. A live terminal that
reports no foreground program also counts as running.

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
(`reports/`), Docker dependency inputs (`check-modcache/`), agent credentials
(`agents/`), stored settings, and the running server's record. Files and
screenshots attached in the browser conversation are saved in a sibling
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
projects are idle. The next operation recreates it and builds cold. After an
upgrade, you can remove an older project-local cache once all operations
using it have finished.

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
started in Herdr inherits the Herdr core's environment. For example, Docker
settings for that server must be available to the core. The detached process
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
| `<UserConfigDir>/highbay/operator` exists but is not a folder of this account that only this account can open; it is checked before any record is read | `prepare operator storage root <folder>: <cause>; make it a folder of this account that only this account can open (chmod 700 <folder>, and chown -R it to this account if another account owns it), then try again` |
| A project's state folder is closed to this account or owned by another, or a new project cannot list the folder that holds them | `the Highbay state folder <folder> cannot be used: <cause>; make it a folder of this account that only this account can open (chmod 700 <folder>, and chown -R it to this account if another account owns it), then try again` |
| The project's state folder cannot be created | `project state folder <folder> could not be created: <cause>; make <UserConfigDir>/highbay/operator a folder this account can write, then try again` |

**Starting, attaching and failures.** A start lock serializes simultaneous
commands. A running server is attached to only after it proves the project's
identity and reports the build it started from, the SHA-256 of its
executable, which must be that of the `highbay` attaching. A server another
build started, such as the one still running after a new `highbay` is
installed, is refused with `highbay: this project's server was started by
another build of highbay; run highbay stop, then highbay`; `highbay stop` stops a
server of any build. A record left by a server that died is stale and is
removed by the next start. With `hc` available, the server runs in its own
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

**`highbay stop`.** Asks the server to shut down in order and waits until it has
released the project, then prints `Highbay stopped.`, or `Highbay is stopped.`
when no server was running. Before its listener closes, the server revokes its
management credential and withdraws its running record. Agent terminals
belong to Herdr Core and can continue after the server stops. Run
[`highbay down`](#highbay-down) to stop all Highbay servers along with
Highbay-started local terminals. Interrupt, termination and hangup signals
cause the same server shutdown. A killed server is recovered by the next
`highbay`.

**Credentials and browser access.** Each server creates a management
credential in memory and publishes it in its private running record after
binding its port; `highbay` and `highbay stop` read it there for each request,
use the literal local address without a proxy, and refuse redirects.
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

<a id="hbay-status"></a>
### `highbay status`

Run `highbay status` in the project folder or one of its subfolders.
`highbay status --json` prints `{"running":false}` when the folder has no saved
project or its server is stopped. It creates no project state or server.
If a server holds the project, the command authenticates and verifies its
project ID, directory and owner. It can read a compatible server started by
a different build. An identity or status error is reported as an error.

When running, the response includes `running: true`, `project_name`,
`directory`, `team`, `stage`, `change_id`, `change_title`,
`attention` and `roles`. Stages are `describe`, `agree`, `build`, `check`,
`approve` and `merged`. The change fields are empty when there is no
selected change. Roles use the same fields as [`get_team`](#get_team).

#### Project management status

The management-only `GET /project/status` uses the same response fields as
[`highbay status`](#highbay-status) without the CLI's `running` flag. It can
consult Git to establish whether the open build was taken by the project
branch, including a manual merge. A status read never starts or stops agents.

<a id="hbay-init"></a>
### `highbay init`

The starter is a system with one service, named after the last element of
`-module`:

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

Its test module declares the evaluation suite with one scenario,
`starts_and_listens`, and Highbay writes its Story table and generated code
from the system. With `-example`, the service answers prices with a helper
agent, the Story declares the finished flow `prices-cookie` (scenario
`prices_cookie`), the test
module adds `prices_tea` and `unknown_item` and a scripted model, and
`AGENTS_QUICKSTART.md` is written at the root. The printed first commit
stages `.gitignore`, `README.md`, `go.mod`, `go.sum`, `design`, `diagram`,
`docs`, `gen`, `services` and `eval` (and `AGENTS_QUICKSTART.md` with
`-example`).

Creates a starter system in `<dir>` with a test module in `<dir>/eval`. It
resolves dependencies, generates each module's code with the generator
[`highbay gen`](#highbay-gen) uses, runs `go vet ./...` and
`go test ./...` in both modules, and prints the commands that make the first
commit and start `highbay` in the project. It builds the project in protected
temporary storage on the destination's file system and moves it to `<dir>` in
one step only when everything succeeded; a failure or interrupt leaves `<dir>`
absent, and it never replaces an existing entry.

- `-dir <path>`: the folder to create; it must not exist *(required)*.
- `-module <path>`: the Go module path, such as `example.com/shop`
  *(required)*. Its last element names the service and must be a lowercase Go
  identifier (`^[a-z][a-z0-9]*$`, not a Go keyword or `main`); otherwise
  `highbay init` refuses with `must end in a service name of lowercase
  letters and digits starting with a letter, other than a Go keyword or
  main`.
- `-highbay-version <version>`: the exact semantic version of
  `github.com/goadesign/highbay` that `eval/go.mod` requires. It defaults to the
  version the `highbay` binary was built from and is required for a `(devel)` or
  `+dirty` build; `latest` and branch names are refused.
- `-example`: create Highbay's worked example instead of the blank starter.
- `-yes` authorizes installation of the pinned protobuf tools if the starter's
  design declares a gRPC transport.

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
that differs from the binary the run verified, prevents approval; the
refusal names no folder path and ends with the step "publish the binaries
the run built, whose folder the run's Verification evidence shows, into the
release folder that the promotion settings name, in a folder named after the
commit, or remove the promotion settings". The Studio's **Verification evidence**
shows the selected run's folder of built binaries under `Binaries`. Without
promotion settings, an approval
records no release binaries. A stored file the server cannot accept, such
as one with any other field (`suite_id`), stops the server while it starts;
the shown error ends by naming
`highbay promotion show` to see the settings, `highbay promotion set <file>` to
store them again and `highbay promotion remove` to remove them, then `highbay`.
Approval never merges or deploys.

<a id="hbay-preview"></a>
### `highbay preview`

Reads a design module into a snapshot (`go.mod`, `go.sum` and non-test `.go`
files, never following symlinks; run `go mod tidy` first if `go.sum` is
missing), evaluates it, and prints the architecture as
indented JSON to standard output: `system_name`, `declarations`, C4
`containers` and `edges`, `agent_policies`, `tools`, and `stories` when the
design declares Stories. For a system, `containers` lists each service,
agent and toolset and the C4 model's people, systems and containers, and
each Story's `flows` list their steps and `complete`, which is `true` for a
finished flow. Then it writes one
summary line to standard error, such as
`highbay: "incidents": 14 container(s), 15 boundary edge(s), 1 agent policy(s), 2 tool contract(s)`
for the [Incidents example](../examples/incidents/README.md).
It needs no server, no Change Card and no model key. Interrupt and termination
signals cancel it; it removes its temporary folders before exiting, or names
one it could not remove. It does not report a system's Areas, Decisions or
[design evaluation](#design-evaluation) diagnostics; the Studio and
[`get_studio_snapshot`](#get_studio_snapshot) show them.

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

Regenerates a design module from its Go design (`design/`, and in a system
also `services/<svc>/design/` and `diagram/`) and replaces `gen/` in one
atomic rename. Generated subfolders the design no longer produces disappear.
Top-level files in `gen/` that Highbay did not generate are kept. Highbay
also updates the generated files it owns elsewhere in the module. If a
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
| Declares a Model design in `diagram/` | `diagram/design.json` for the C4 views. A system with service designs under `services/<svc>/design/` also gets the typed clients declared by C4 relationships under `services/<caller>/clients/<package>/` and `gen/highbay_imports.json`, which records each service's generated import paths for the [import check](#import-check). Each client has private request and result types and a `mocks/` package (`mocks/mock_gen.go`). |
| Declares agents | `AGENTS_QUICKSTART.md`, Goa-AI's guide to the design's agents and tools. Highbay replaces its parts that name commands to run with steps that use Highbay's operations, and replaces its evaluation section when the design declares no evaluation suite. |
| Is a Highbay test module generated from its own design: its path is `<module>/eval`, its design declares exactly one evaluation suite, and it has an `acceptance` package | The program `gen/cmd/<service>-evals/main.go`, built from the generated tests and the `acceptance` package's `Name`, `Hooks`, `New`, `Live` and `LiveThroughGateway`, for one binary named `acceptance.Name`. A missing scenario method then fails to compile. Every run declares the environment `scripted-model`. `AGENTS_QUICKSTART.md` gains a section naming those five names. A system's test module is generated from the system instead; see [the system's test module](#system-test-module). |

Each kind of C4 relationship gives the caller one client package:

| The relationship | The client package `services/<caller>/clients/<package>/` holds |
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

For each service-backed C4 container, Highbay writes
`services/<service>/cmd/<service>/main.go` and
`services/<service>/dependencies_gen.go`. The Builder implements
`New(ctx, Dependencies)` in the service package. The factory receives the
clients selected by the design and returns the service and its cleanup
function. The generated command starts the selected transports and mounts
`/livez` and `/readyz`. It takes the reserved listener descriptors when
started by verification.

A build's base commit holds all of this generated code: a Builder never runs
generation on a Studio slice, and [`generate_code`](#generate_code) there
only refreshes the mocks of external clients.

<a id="system-test-module"></a>

**The system's test module.** `eval/` is a separate Go module whose path ends
in `/eval`. Highbay's Tester preparation and report check (see
[builds and assignments](#builds-and-assignments)) generate it against the
build's base commit: they write the Story table `eval/design/story_tests.go`
and `eval/gen/`, including `eval/gen/topology/cluster_gen.go` and the
evaluator program `eval/gen/cmd/<system>-evals/main.go`.

`highbay gen -dir eval` generates the same files from a shell. It takes this
path when `eval/go.mod` names the module `<system>/eval` and replaces
`<system>` with `..`. It reads the system's authored design at `..`, writes
the Story table from the system's finished flows, and generates `eval/gen/`;
it reads none of the system's generated files, so they need not be current.
It refuses, changing nothing, when:

- the module at `..` is another one: `the module at .. is "<module>", but
  eval/go.mod names "<system>"`;
- the system's module path does not end in a valid service name;
- the system's design reports any diagnostic: `the Studio system design has
  a diagnostic (<code>): <message>`.

It then prints `The evaluator was generated. Run GOWORK=off go test ./... in
<dir> to check the acceptance package against it.`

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
the build's tests commit, which **Verification evidence** shows under `What
was verified` (`Tests`). When the project uses stored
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

A system's generated evaluator, `eval/gen/cmd/<system>-evals/main.go`, uses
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
| The user | A browser session from the Studio | Answering Decisions and dismissing review notes, agreeing changes, building, approving, diagram layouts, the live target's model, and the team's conversation, agent startup, and terminals |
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
| [`wait_for_changes`](#wait_for_changes) | ✓ | | | | | | HTTP |
| [`get_change`](#get_change) | ✓ | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`propose_change`](#propose_change) | | ✓ | | | | | MCP tool and HTTP |
| [`revise_change`](#revise_change) | | ✓ | | | | | MCP tool and HTTP |
| [`confirm_intent`](#confirm_intent) | ✓ | | | | | | MCP tool and HTTP |
| [`decline_revision`](#decline_revision) | ✓ | | | | | | MCP tool and HTTP |
| [`get_studio_snapshot`](#get_studio_snapshot) | ✓ | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`answer_decision`](#answer_decision) | ✓ | | | | | | HTTP |
| [`dismiss_skeptic_finding`](#dismiss_skeptic_finding) | ✓ | | | | | | HTTP |
| [`submit_design_review`](#submit_design_review) | | | ✓ | | | | MCP tool and HTTP |
| [`save_diagram_layout`](#save_diagram_layout) | ✓ | | | | | | HTTP |
| [`write_baseline_layout`](#write_baseline_layout) | ✓ | | | | | | HTTP |
| [`refresh_story`](#refresh_story) | | ✓ | | | | | MCP tool and HTTP |
| [`get_story_refresh`](#get_story_refresh) | ✓ | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`update_draft`](#update_draft) | | ✓ | | | | | MCP tool and HTTP |
| [`highbay://golden-path`](#mcp-resources) (`golden_path`) | ✓ | ✓ | ✓ | ✓ | ✓ | | MCP resource and HTTP |
| [`open_views`](#open_views) | ✓ | ✓ | | | | | MCP tool and HTTP |
| [`init_project`](#init_project) | | ✓ | | | | | MCP tool and HTTP |
| [`generate_code`](#generate_code) | | | | ✓ | | | MCP tool and HTTP |
| [`check_project`](#check_project) | | | | ✓ | | | MCP tool and HTTP |
| [`update_dependencies`](#update_dependencies) | | | | ✓ | | | MCP tool and HTTP |
| [`read_check_output`](#read_check_output) | ✓ | ✓ | | ✓ | | | MCP tool and HTTP |
| [`preview_architecture`](#preview_architecture) | ✓ | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`diff`](#diff) | ✓ | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`start_build`](#start_build) | ✓ | | | | | | HTTP |
| [`drop_build`](#drop_build) | ✓ | | | | | | HTTP |
| [`set_build_queue`](#set_build_queue) | ✓ | | | | | | HTTP |
| [`set_build_paused`](#set_build_paused) | ✓ | | | | | | HTTP |
| [`get_build`](#get_build) | ✓ | ✓ | | ✓ | ✓ | | MCP tool and HTTP |
| [`get_test_findings`](#get_test_findings) | ✓ | | | | | | HTTP |
| [`list_builder_assignments`](#list_builder_assignments-and-get_builder_assignment) | | | | ✓ | | | MCP tool and HTTP |
| [`wait_for_builder_assignment`](#list_builder_assignments-and-get_builder_assignment) | | | | ✓ | | | MCP tool and HTTP |
| [`get_builder_assignment`](#list_builder_assignments-and-get_builder_assignment) | | | | ✓ | | | MCP tool and HTTP |
| [`list_test_writer_assignments`](#list_test_writer_assignments-and-get_test_writer_assignment) | | | | | ✓ | | MCP tool and HTTP |
| [`wait_for_test_writer_assignment`](#list_test_writer_assignments-and-get_test_writer_assignment) | | | | | ✓ | | MCP tool and HTTP |
| [`get_test_writer_assignment`](#list_test_writer_assignments-and-get_test_writer_assignment) | | | | | ✓ | | MCP tool and HTTP |
| [`report_tests_finished`](#report_tests_finished) | | | | | ✓ | | MCP tool and HTTP |
| [`start_live_target`](#start_live_target) | | | | ✓ | | | MCP tool and HTTP |
| [`stop_live_target`](#stop_live_target) | ✓ | | | ✓ | | | MCP tool and HTTP |
| [`get_live_target`](#get_live_target) | ✓ | | | ✓ | | | MCP tool and HTTP |
| [`draft_override`](#draft_override) | | | | ✓ | | | MCP tool and HTTP |
| [`configure_model`](#configure_model) | ✓ | | | | | | MCP tool and HTTP |
| [`get_model_connection`](#get_model_connection) | ✓ | | | | | | HTTP |
| [`hand_over_model_settings`](#hand_over_model_settings) | | | | | | ✓ | HTTP |
| [`verify_change`](#verify_change) | | | | ✓ | | | MCP tool and HTTP |
| [`get_verification`](#get_verification) | ✓ | ✓ | | ✓ | ✓ | | MCP tool and HTTP |
| [`review_verification`](#review_verification) | ✓ | | | | | | MCP tool and HTTP |
| [`list_verifications`](#list_verifications) | ✓ | ✓ | | ✓ | ✓ | | MCP tool and HTTP |
| [`approve_merge`](#approve_merge) | ✓ | | | | | | MCP tool and HTTP |
| [`merge_change`](#merge_change) | ✓ | | | | | | HTTP |
| [`approve_and_merge`](#approve_and_merge) | ✓ | | | | | | HTTP |
| [`list_traces`](#list_traces) | ✓ | ✓ | | ✓ | | | MCP tool and HTTP |
| [`get_team`](#get_team) | ✓ | | | | | | HTTP |
| [`get_team_conversation`](#get_team_conversation) | ✓ | | | | | | HTTP |
| [`send_team_message`](#send_team_message) | ✓ | | | | | | HTTP |
| [`restart_team_role`](#role-controls) | ✓ | | | | | | HTTP |
| [`create_terminal_ticket`](#terminal-stream) | ✓ | | | | | | HTTP |
| [`attach_role_terminal`](#terminal-stream) | ✓ | | | | | | WebSocket |
| [`start_team_agents`](#start_team_agents) | ✓ | | | | | | HTTP |
| [`list_team_agent_options`](#list_team_agent_options) | ✓ | | | | | | HTTP |
| [`dismiss_team_notice`](#dismiss_team_notice) | ✓ | | | | | | HTTP |
| `get_browser_session` (`GET /project/browser-session`) | ✓ | | | | | | HTTP |
| [`get_update_status`](#get_update_status-and-apply_update) (`GET /project/update`) | ✓ | | | | | | HTTP |
| [`apply_update`](#get_update_status-and-apply_update) (`POST /project/update`) | ✓ | | | | | ✓ | HTTP |
| `identity` (`GET /project/identity`) | | | | | | ✓ | HTTP |
| [`ensure_team`](#ensure_team-management) (`POST /project/team`) | | | | | | ✓ | HTTP |
| [`attach_guide`](#attach_guide) (`POST /project/attach-guide`) | | | | | | ✓ | HTTP |
| [`status`](#project-management-status) (`GET /project/status`) | | | | | | ✓ | HTTP |
| `stop` (`POST /project/stop`) | | | | | | ✓ | HTTP |
| `browser_link` (`POST /project/browser-link`) | | | | | | ✓ | HTTP |

The user's browser session sends HTTP only, so the user-only MCP tools
(`confirm_intent`, `decline_revision`, `configure_model`, `review_verification`,
`approve_merge`)
appear in no agent's tool list. `highbay` and `highbay stop` call the management
operations. The Studio exchanges its single-use link with
`POST /project/browser-session` (`exchange_browser_link`). The response
contains `session`, `project_name`, the server's `version` and `ui_build`, the
digest of the page the server serves. The browser stores the session in
origin-scoped local storage and sends `Authorization: Bearer <session>`. On
reload or when a second tab opens, `GET /project/browser-session`
(`get_browser_session`) validates that credential and returns the same
fields; the page compares `ui_build` to notice a new page after a restart. An
invalid credential returns `401`. Coding agents authenticate with their own
role's bearer credential.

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
the server already runs that version) and `version`. The Studio's **Update &
Restart** and [`highbay update`](#highbay-update) use them.

| Refusal | When |
| --- | --- |
| `release_unavailable` (`502`) | The release metadata, archive, checksums or Homebrew formula could not be fetched or verified, or this Highbay build does not check for releases. |
| `conflict` (`409`) | `apply_update` only: an update is already running; this installation cannot update itself (the message names the manual command); the version would downgrade the installed binary; the release could not be installed here (`… could not be installed here; update it from a terminal with highbay update`); or it was installed but its setup did not finish (`… is installed but its setup did not finish; run highbay up in a terminal, then start Highbay again`). |
| `unprocessable` (`422`) | `apply_update` only: `version` is not three numbers (`the version to install must be three numbers, such as 0.5.1`). |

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

The messages in the first two rows are those of the operations agents and the
Studio call. The management operations answer the same statuses with
messages of their own.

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

#### `list_changes`

`GET /changes`. **Input:** none. **Output:** `ChangeList` (`changes`,
`version`, `approval_available`, `initializing_phase?`, `draft_state?`,
`target_branch?`, `build_queue`, `build_paused`, `open_build?`).

Lists the project's Change Cards, most recently saved first (ties by
`change_id`). While [`init_project`](#init_project) is actively creating a
starter project, `initializing_phase` reports the current setup phase so an open
Studio can display live progress on its first-goal screen, and the read skips
workspace promotion and Story-evaluation checks so it answers without waiting
for `init_project` to release the workspace; `initializing_phase` is omitted
otherwise. While `changes` is empty and `initializing_phase` is omitted,
`draft_state` reports progress toward the project's first Change Card
(`initialized`, `editing`, `evaluating_story`, `story_ready`, or
`story_failed`), and is omitted before starter/draft work begins or once a
Change Card exists. Each item has `change_id`, `summary`, `status`
(`needs_confirmation` or `confirmed`), the `request_revision` in force,
`proposed_revision` while a proposed revision waits, `saved_at`, and
`latest_verification`, absent when no run was started. `approval_available` is
`false` while `initializing_phase` is present, and `false` when the server runs
no verification, even with a promotion target, the
release check that stored promotion settings configure. It is also `false`
when resolving that target fails: the list still answers, and the error is
recorded on the read's span
(`highbay.controlplane.list_changes`, or `highbay.controlplane.wait_for_changes`
on each of its polls). Outside initialization, a server started by `highbay`
always runs verification, with or without promotion settings, so there it is
`true` unless resolving stored promotion settings fails.
`build_queue` lists the agreed changes waiting to build, in the user's
priority order, each as `change_id`, its pinned `request_revision` and
`last_error?`; `build_paused` says whether the user paused automatic starts;
and `open_build` (`change_id`, `request_revision`, `started_at`) names the
build that holds the queue while it is started and neither merged nor dropped.
See [`set_build_queue`](#set_build_queue).
While `open_build` is present, `target_branch` names the local branch checked out in
the project: the branch [`approve_and_merge`](#approve_and_merge) and
[`merge_change`](#merge_change) merge into. It is omitted without `open_build`
or HEAD is detached, and also when reading it fails; the error is then
recorded on the read's span and the merge reads the branch again itself.
`version` changes whenever a listed value, `initializing_phase`, `draft_state`, `target_branch`, the build queue, its pause or `open_build` changes, and also when a build, the
team, the Story evaluation or the live target changes. A card, build or run
that cannot be read fails the call instead of being left out.

`latest_verification` describes the change's most recently accepted run:

| Field | Meaning |
| --- | --- |
| `run_id` | The run, as [`get_verification`](#get_verification) reads it. |
| `state` | `running`, `passed`, `failed` or `not_completed`. |
| `inputs_current` | `true` when the run names the agreed revision and the tests a run of that revision would use. Without stored verification settings, the change's build must be of the agreed revision and its accepted tests commit must be the run's; a later report, or the acceptance of another commit, makes the fact `false`. With stored verification settings, the run must have used the evaluator those settings name: the same repository, commit, module and command. |

The latest run stays readable as history whatever `inputs_current` says. The
fact compares the revision and the tests only: it says nothing about working
files, a deployment or an approval.

#### `wait_for_changes`

`GET /change-updates?since=<version>`. **Output:** `ChangeListVersion`
(`version`).

The Studio's waiting read. It answers as soon as the change list's
`version` differs from `since`, or after a few seconds with the same version.
It is traced but never saved in the diagnostics history.

#### `get_change`

`GET /changes/{change_id}`. **Output:** `ChangeCardResult`.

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
has this `change_id`.

The card and a proposed revision also carry the Skeptic's review of that
revision:

| Field | Meaning |
| --- | --- |
| `skeptic_status` | `pending` (a complete Studio revision owes review), `running` (the Skeptic was started), `reviewed`, `same_model_family` (reviewed, but the Skeptic and the Architect run the same agent family), `waived_while_running` (the user agreed without waiting for the review), or `did_not_run` (the Skeptic could not be started, the Studio draft is still incomplete, or no review applies, as for a card saved before the Studio). |
| `skeptic_findings` | The review notes, as [`submit_design_review`](#submit_design_review) records them, carried forward across revisions. |

The Studio reads a card's full design through
[`get_studio_snapshot`](#get_studio_snapshot).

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
hide it; the card file keeps it. After the user rebuilds an unmerged,
undropped open build of the same change, Highbay's check of a report accepts the
same commit again only while that build's branch `highbay/tests-<n>` still
points at it and the files it checked are exactly the files that commit holds.
A build started after a merge or drop is a new numbered build on a new
`highbay/tests-<n>` branch at the project's current commit, so the earlier
approval stays hidden.
When the tests still match and promotion settings are stored but the
release binaries cannot be read, `unverified_approval` carries the saved
approval and this `reason`: "Saved approval for candidate
commit <commit> could not be verified because the release binaries could not
be read. Publish the binaries the run built into the release folder that the
promotion settings name, in a folder named after the commit, and press Check
again in Verification evidence; or remove the promotion settings with highbay
promotion remove and restart Highbay; or press Approve & Merge on a newly
verified run." The read records why on its `controlplane.check_approval` span: the
event `approval.hidden_tests_changed` when the tests changed, and the error
when the release binaries cannot be read.

#### `propose_change`

`POST /changes/propose`. **Input:** `change_id`, `prompt`,
`story_refresh_op_id?`, `analysis`. **Output:** `ChangeCardResult`.

Saves the Architect's analysis of a request as a Change Card waiting for the
user. Highbay runs no model to propose or revise, so these operations need no
model key. The Architect reads [`highbay://golden-path`](#mcp-resources), drafts only
in the `.highbay-draft` folder [`refresh_story`](#refresh_story) returns, and
sends `analysis`:

| Field | Content |
| --- | --- |
| `summary` | What changes for the user in one or two short sentences, up to 280 characters. |
| `ambiguities` | Card-level questions, each a one-sentence `question` with at least two distinct one-line `options`, an optional `explanation` (at most 600 characters) and an optional `draft_option` (the exact string in `options` that the evaluated draft already implements). For a system design, the Architect defines [Decisions](#studio-decisions) at the flow or step each choice affects and sends `[]`. While a card question remains, the Studio does not let the user agree: the status line says `N questions to turn into decisions`, a notice above the design lists them after `N questions to turn into decisions.` with **Ask the Architect to turn them into decisions**, which sends the Architect the questions about the change ([`send_team_message`](#send_team_message)), and the primary button's reason reads `The change still has N questions to turn into decisions. Ask the Architect, from the notice above the design or in the conversation, to turn them into decisions you can answer here.` |
| `examples` | Concrete card-level examples (`scenario`, `input_summary`, `expected_outcome`, and `verification_kind`: `deterministic` or `model_judged`). A card whose evaluated design is a system's (see [Design evaluation](#design-evaluation)) may pass `[]` when its examples live on Story flows (`required_tests[].example_ids`); any other card needs at least one (`examples: at least one example is required`). `verification_kind` is a saved label for people and the Tester. Verification runs the scenarios of the selected suite, the tests Highbay accepted for the build or, with stored [verification settings](#highbay-verification-and-highbay-promotion), the operator's evaluator; the label does not select how or whether one runs. |
| `preserved_behaviors` | The behaviors the change must keep, possibly none. |

Highbay numbers the questions `<change_id>-ambiguity-NN` and the examples
`check_01`, `check_02`, …, keeps every text as sent, computes
`request_revision`, and saves the card as `needs_confirmation`, even with no
question. With `story_refresh_op_id`, it saves what that succeeded
[`refresh_story`](#refresh_story) operation evaluated from the draft—its
design, Stories, architecture, `go.mod` and made-from record—without reading
any file. A project folder with a `go.mod` requires `story_refresh_op_id` for a
new card; with neither a `go.mod` nor `story_refresh_op_id`, the card records no
design.

When the evaluated design is a system's, Highbay also evaluates the design of
the project commit the draft started from, the baseline the
[agreement check](#confirm_intent) compares against (a commit whose design
does not compile leaves no baseline and refuses nothing). When the saved
revision's evaluation reports no diagnostic that blocks agreement (and at least
one flow is finished, when it has flows), Highbay sets `skeptic_status` to
`pending` and starts the Skeptic; otherwise `skeptic_status` is `did_not_run`
until a later revision completes the draft (see
[`submit_design_review`](#submit_design_review)).

| Refusal | When |
| --- | --- |
| `conflict` (`409`) | `change_id` already has a card. |
| `drafted_before_drop` (`409`) | The user dropped a build after `story_refresh_op_id` was evaluated; call `refresh_story` to remake and evaluate the draft from the project folder, then propose again. |
| `unprocessable` (`422`) | `change_id` or `prompt` is blank; the analysis breaks a rule that spans fields (message starting `invalid analysis:`, such as a question that repeats an option or names a `draft_option` that is not one of its `options`); `story_refresh_op_id` does not name the owner's current succeeded `refresh_story` operation (the message names `refresh_story`); or the project folder holds a `go.mod` and `story_refresh_op_id` is omitted. |

Highbay cannot judge whether an analysis is complete or right; the user does
that when confirming.

#### `revise_change`

`POST /changes/revise`. **Input:** `change_id`, `request_revision`, `prompt`,
`revision_note`, `story_refresh_op_id?`, `analysis` (as for `propose_change`, with
`examples[].prior_id` and `removed_example_ids`). **Output:**
`ChangeCardResult`.

`prompt` is the change's complete feature request as it now stands, restated
in full: every requirement that still applies, with additions, changes and
removals applied, so a dropped or replaced requirement no longer appears. It is
never only the difference. `revision_note` says what this revision changes and why,
for example "Legal requires pre-approval before a listing goes live". The card
and a proposed revision return the note as `revision_note`, and the Studio
shows it as `The Architect's note`; confirming or adopting the revision keeps it. A
card made by `propose_change`, and a revision saved before notes were recorded,
has none. The note is saved with the revision but is not part of its
`request_revision`, which covers `prompt` and the rest of the card's content:
a revision that repeats an earlier one's content keeps that `request_revision`
and records the newer note.

Saves the next revision of a change. `request_revision` names the latest
revision the Architect read: the waiting proposed revision's, when one waits,
otherwise the card's. It is checked when the call starts and again before the
save.

| The change is | The revision |
| --- | --- |
| `needs_confirmation` | Replaces it. |
| `confirmed` | Is saved as the proposed revision beside the agreed one, replacing any earlier proposed revision. The agreed revision stays in force with its answers, approval, Story and design source, and previews, builds, verification and approval keep working on it until the user adopts or declines the proposed revision. |

The Architect keeps or edits each current example by naming it in `prior_id`,
lists each dropped one in `removed_example_ids`, and restates the decisions
that still hold, because the revision has no confirmed answers of its own.
Kept and edited examples keep their IDs; added ones get the lowest free
`check_NN`. A question keeps its ID when the revision repeats its text
exactly, apart from surrounding spaces; a question with new text gets the
lowest `<change_id>-ambiguity-NN` that neither revision uses.

The answers the user chose on the revised revision bind the new one:

| The answer is | The new revision |
| --- | --- |
| In `pending_answers` | Must keep that question's text and name the answer as its `draft_option`, which requires it among the `options`. Otherwise the call is refused and names the question and answer. The answer then appears in the new revision's `draft_answers`. |
| In `draft_answers` | Must still accept the answer when it keeps the question's text; otherwise the call is refused and names the question and answer. The answer then carries over, unless the revision adds other options to the question. A revision that rewords or removes the question drops the answer. |
| A confirmed answer of the agreed revision | Carries over to `draft_answers` when the new revision keeps the question's text, still accepts the answer and adds no other option to the question; otherwise it is dropped and the user answers that question again. |
With `story_refresh_op_id`, the revision saves what that succeeded
[`refresh_story`](#refresh_story) operation evaluated from the draft—its
design, Stories, architecture, `go.mod` and made-from record—without reading
any file; without `story_refresh_op_id`, it keeps every saved snapshot field of
the revision it revises (design, Stories, architecture, `go.mod` and made-from
record), even with zero Stories, and a project folder with a `go.mod` refuses
an omitted `story_refresh_op_id` when the revision being revised has no design.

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
- **Decision answers.** On a revision made with `story_refresh_op_id`, an
  answer waiting for the Architect (`pending_architect`) on an option that
  declares structural changes is checked against the revision: when the
  revision makes those changes, the answer becomes `confirmed`; otherwise it
  stays `pending_architect` and the evaluation gains an `option_mismatch`
  diagnostic. Without such a check:
  - an answer that now names an option declaring `NoStructuralChange()`
    becomes `confirmed`;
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
  [`answer_decision`](#answer_decision).

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | `request_revision` is not the latest revision, including the agreed revision while a proposed revision waits. |
| `drafted_before_drop` (`409`) | The user dropped a build after `story_refresh_op_id` was evaluated; call `refresh_story` to remake and evaluate the draft from the project folder, then revise again. |
| `unprocessable` (`422`) | Blank text, including a blank `prompt` or `revision_note`, an example not accounted for exactly once, an answer in `pending_answers` the revision drops or does not implement, a kept question that no longer accepts its answer in `draft_answers`, `story_refresh_op_id` does not name the owner's current succeeded `refresh_story` operation, or the project folder holds a `go.mod` and `story_refresh_op_id` is omitted when the revision being revised has no design. |

#### `confirm_intent`

`POST /changes/confirm`. **Input:** `change_id`, `request_revision`,
`answers`, `examples`, `waive_skeptic?` (default `false`). **Output:**
`ChangeCardResult`.

The user's **Agree & Build**, **Agree without review** and **Adopt it** in the
Studio. It
confirms a waiting card, refines an agreed card, or adopts the proposed
revision named by `request_revision`. `answers` maps every open card question's
`id` to exactly one of its `options`, character for character (`{}` when the
card has none). `examples` requires at least one entry unless the card's
evaluated design is a system's, whose examples live on Story flows; then it
may be `[]`. Adopting makes
the proposed revision the agreed one, records the user in `confirmed_by`, and
carries over no approval. Changed answers or examples give the card another
`request_revision` and clear its approval; a submission that changes nothing
keeps both and returns the approval as [`get_change`](#get_change) does. When an
ambiguity declares `draft_option`, confirming an option that differs from
`draft_option` is refused with `unprocessable`: that choice requires the Architect
to update the draft design, Story, examples or preserved behaviors with
`revise_change` first, as does a decision no option expresses. Every
confirmation drops the answers recorded on the change (`draft_answers` and
`pending_answers`), including one that changes nothing on an agreed card:
agreeing to it again takes back a change to an answer the user had asked for.

Confirming also queues the change to build: it joins the end of the
[build queue](#set_build_queue) at its agreed revision, or keeps its place
with the new revision when already queued. A revision the open build already
built or is building is not queued again. If the queue cannot be saved, the
confirmation is still saved and the error says so; reorder the queue to add
the change.

<a id="agreement-gate"></a>

**The agreement gate.** When the revision being confirmed has a saved
[design evaluation](#design-evaluation) of a system, `confirm_intent` first
checks that nothing blocks agreement, and refuses with `unprocessable` and
the first blocker's message otherwise. The gate applies to every
`confirm_intent` on such a revision, whatever the caller saw.
[`get_studio_snapshot`](#get_studio_snapshot) reports the same verdict on a
proposal as `agreement`: `state` (`ready`, `skeptic_running` or `blocked`)
and the `blockers`, in the order `confirm_intent` checks them; the Studio
shows what the server reports there. The blockers:

| Blocker `kind` | When | Message starts |
| --- | --- | --- |
| `decision` | A Decision on a finished flow has no answer, or its answer is not settled: `draft`, `pending_architect`, `options_updated`, or `superseded`. An answer is settled when it is `confirmed`, or `superseded` by another Decision whose answer is settled; an answer superseded by an unrelated edit (`intervening_edit`) is not. | `decision "<key>" (<prompt>) has no recorded answer; choose an option before confirming Agreement`, or a message naming the answer's state, such as `decision "<key>" options changed since your answer was recorded; reconfirm your choice before confirming Agreement` |
| `review_note` | A `needs_decision` review note whose target did not change since the review is neither dismissed nor addressed by a settled Decision. | `Skeptic finding "<id>" (<title>) requires resolution: answer its linked Decision or dismiss it with a reason before confirming Agreement (Agree without review never waives landed findings)` |
| `evaluation_failed` | The design evaluation failed. | `system design evaluation failed: …` |
| `evaluation_not_run` | The draft has not been evaluated yet, or its evaluation is running. | `system design has not been evaluated yet; run refresh_story …` or `system design evaluation is currently running; wait for it to finish …` |
| `diagnostic` | The evaluation reported a diagnostic other than `missing_service_doc`. An `unresolved_key` or `missing_c4_edge` on an unfinished flow does not block. | `system design still has unresolved diagnostic [<code>]: <message>; ask your Architect to resolve it and revise the change before confirming Agreement` |
| `missing_specification` | A service has no `docs/design/<svc>.md`, that file lacks `@service:<svc>`, or `docs/design/index.md` is missing or empty. | The diagnostic's own message, such as `service "intake" has no specification file at docs/design/intake.md` |
| `missing_flow_or_example` | The system declares no Goa service; no flow is finished; or, compared with the baseline, no finished flow, flow example or service contract changed, or a changed service is exercised by no new or structurally changed finished flow and by no changed example on a finished flow. | `at least one Goa service contract must be declared before confirming Agreement`, `at least one Studio Flow must reach a complete outcome before confirming Agreement`, or a message naming the service |
| `skeptic_running` | No other blocker, and `skeptic_status` is `pending` or `running`. | `Skeptic review is still pending or running; wait for submit_design_review or set waive_skeptic=true (Agree without review)` |

The baseline is the agreed revision's evaluation when adopting a proposal, and
the project commit's evaluation captured by `propose_change` when confirming a
waiting card; refining an agreed card has none. When confirming a waiting card
or adopting a proposal, any card, a system's or not, is also refused while
the Architect's latest `refresh_story` for it is running or failed.

`waive_skeptic: true` is the Studio's **Agree without review**. It waives only
a review that is still `pending` or `running`, and records `skeptic_status:
waived_while_running`. Review notes that have already landed are never waived.
When another blocker remains, the call is refused with that blocker's
message; when the review already finished, it is refused with `Skeptic review
already finished (<status>); waive_skeptic applies only while Skeptic review
is pending or running`. Notes the Skeptic submits after the user agreed this
way are held for the change's next revision.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | A stale `request_revision`, or refining the agreed revision while a proposed revision waits (the message names **Adopt** and **Decline**). |
| `unprocessable` (`422`) | The [agreement gate](#agreement-gate) is not met (the first blocker's message); `waive_skeptic` on a revision without a pending or running review, or on a card whose design is not a system's; or one message naming every missing answer, every answer that is not an option or differs from `draft_option`, and every unknown question `id`. |

#### `decline_revision`

`POST /changes/decline`. **Input:** `change_id`, `request_revision` (the
proposed revision's, 64 lowercase hex characters). **Output:**
`ChangeCardResult`.

The user's **Decline it**. The proposed revision is removed; the agreed revision
stays exactly as saved.

| Refusal | When |
| --- | --- |
| `400` | `change_id` is empty or `request_revision` is malformed. |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | No proposed revision waits, or `request_revision` is not the waiting one. |

### The Studio

These operations read a system's evaluated design and record what the user
and the Skeptic decide about it. They apply to Change Cards whose saved
[design evaluation](#design-evaluation) is a system's.

#### `get_studio_snapshot`

`GET /studio/snapshot` or MCP tool `get_studio_snapshot`. **Input:**
`change_id?`, `request_revision?`. **Output:** `StudioSnapshotResult`.

Reads one *subject*'s evaluated design and changes nothing. The Studio draws
every view from it; the Architect, the Skeptic and the Builders read it to
see the same design.

| Input | Subject (`subject_kind`) |
| --- | --- |
| No `change_id` | `repository_head`: the design in the project's current commit (`head_commit`). Highbay evaluates it when the commit holds Go design files with `go.mod` and `go.sum`. `head_verified` is `true` when the latest verification run of one of the owner's changes passed at that commit, or an approval of one of the owner's cards names it; the Studio otherwise shows `Design read from repository · Not yet checked`. |
| `change_id` | The latest revision: `proposal` while the card waits for agreement or a proposed revision waits beside it, `confirmed` otherwise. |
| `change_id` and `request_revision` | The named revision: the card's own revision (`confirmed` once agreed, `proposal` before), or the waiting proposed revision (`proposal`). |

| Field | Meaning |
| --- | --- |
| `refresh_state` | The evaluation's state: `none`, `running`, `succeeded`, `succeeded_with_diagnostics` or `failed`. For the Architect's current draft proposal, a running or failed `refresh_story` replaces the saved outcome. |
| `stale` | `true` when the draft's latest evaluation failed and the snapshot shows the last design that evaluated. A `compile_error` diagnostic then carries the failure. |
| `diagnostics` | The evaluation's [diagnostics](#design-evaluation) (`code`, `file?`, `line?`, `flow_key?`, `target_key?`, `message`). |
| `areas`, `flows`, `decisions` | The Story's Areas, causal flows (steps with `kind` `trigger`, `happens` or `reaction`, `after`, `when`, branches, examples, Decisions), and every Decision with its options and their declared `deltas`. |
| `decision_answers` | The user's answers to Decisions on this revision (see [`answer_decision`](#answer_decision)). |
| `skeptic_status`, `skeptic_findings` | The Skeptic's review of this revision; always `did_not_run` and empty for `repository_head`. |
| `agreement` | Present only for a `proposal`: `state` (`ready`, `skeptic_running` or `blocked`) and the `blockers` of the [agreement gate](#agreement-gate), in the order `confirm_intent` checks them. |
| `trace_ticks` | The step-through moments of each flow, branch and example: the steps that fire together, with the container, relationships, contract and example value each one uses. |
| `service_contracts` | Per service: transports, Areas, owned state, methods, agents and agent tools, Pulse events and jobs, the client packages it uses, and its `docs/design/<svc>.md`. |
| `pulse_streams`, `pulse_pools` | The declared Pulse streams and worker pools. |
| `model_json`, `layout_json`, `baseline_layout_dirty` | The generated C4 model, its layout (the repository's `diagram/layout.json` with saved layouts merged in), and whether the repository's design has saved layout changes not yet written (see [`save_diagram_layout`](#save_diagram_layout); always `false` for a Change Card). |
| `design_docs` | The Markdown files under `docs/design/` with their contents and `@symbol` references, and, read-only, the design's Go source. |

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `forbidden` (`403`) | The card belongs to another owner. |
| `conflict` (`409`) | `request_revision` names neither the revision in force nor the waiting proposed revision. |

#### `answer_decision`

`POST /changes/{change_id}/decisions/answer`, the user only. **Input:**
`change_id`, `request_revision` (the change's latest revision), `decision_key`,
`seen_revision` (the revision the user saw when choosing), `answer` (an
option's label, or the user's own words). **Output:** `StudioSnapshotResult` of
the latest revision.

The Studio's **Answer** on a Decision. Highbay saves the answer on the latest
revision, bound to `seen_revision`, then gives it a status:

| The answer | Status | What follows |
| --- | --- | --- |
| An option declaring `NoStructuralChange()` | `confirmed` | Nothing; the Decision is settled. |
| An option the Architect marked `DraftOption` | `draft` | Highbay messages the Architect to model the option's effect. |
| An option declaring structural changes, or the user's own words | `pending_architect` | Highbay messages the Architect: `Decision "<key>" (<prompt>): apply answer "<answer>" in the system design draft, run refresh_story, and call revise_change.` The next [`revise_change`](#revise_change) checks that the revision makes the option's changes. |
| Any answer, when the Decision's prompt or options differ between `seen_revision` and the latest revision | `options_updated` | No message; the user chooses again. |

A message that cannot be posted fails the call, but the answer stays saved.
Later revisions can change the status to `confirmed`, `options_updated` or
`superseded` (see [`revise_change`](#revise_change)). For the
[agreement gate](#agreement-gate), an answer is settled when it is
`confirmed`, or `superseded` by another Decision whose answer is settled.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`, the revision has no evaluated system design, or it declares no Decision `decision_key`. |
| `forbidden` (`403`) | The card belongs to another owner. |
| `conflict` (`409`) | `request_revision` is not the latest revision, or the card is agreed and no proposed revision waits (`this Change Card revision is already confirmed; ask the Architect to propose a new revision before changing decisions`). |
| `unprocessable` (`422`) | A blank answer, or a `seen_revision` that is not a revision of this card. |

#### `dismiss_skeptic_finding`

`POST /changes/{change_id}/skeptic-findings/dismiss`, the user only.
**Input:** `change_id`, `request_revision` (the latest revision), `finding_id`,
`reason` (at most 600 characters). **Output:** `ChangeCardResult`.

The Studio's **Dismiss the note**. Records the user's reason on a
`needs_decision` review note of the latest revision, so it no longer blocks
agreement.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`, or no review note has this `finding_id`. |
| `forbidden` (`403`) | The card belongs to another owner. |
| `conflict` (`409`) | `request_revision` is not the latest revision, or the card is agreed and no proposed revision waits. |
| `unprocessable` (`422`) | A blank reason, or a note whose status is not `needs_decision` (`skeptic finding "<id>" has status "model_reviewed"; only needs_decision findings require dismissal`). |

#### `submit_design_review`

`POST /changes/{change_id}/design-review` or MCP tool `submit_design_review`,
the Skeptic only. **Input:** `change_id`, `reviewed_revision` (the revision it
read), `findings`. **Output:** `SubmitDesignReviewResult` (`change_id`,
`request_revision`, `skeptic_status`, `findings`).

**When the Skeptic runs.** When `propose_change` saves a complete system
revision—or `revise_change` saves a complete revision whose prior revision was
incomplete or whose structure/flows changed—Highbay sets `skeptic_status` to
`pending`. Highbay decides whether to start the Skeptic when saving that
revision, for the project owner's team: it starts the Skeptic with the saved
choice or an installed agent of another family than the Architect's when one
exists, and sets `running`; if it cannot start one, it sets `did_not_run`. When
the saved revision's evaluation has a diagnostic that blocks agreement (or has
flows with none finished), `skeptic_status` is `did_not_run` until a later
revision completes the draft. Findings the [agreement gate](#agreement-gate)
does not count, such as `unresolved_key` on an unfinished flow, do not keep it
from starting. The Skeptic works in a private folder outside the repository and
may only read: its tools are `list_changes`, `get_change`, `get_story_refresh`,
`get_studio_snapshot`, `preview_architecture`, `diff`, the Golden Path and
`submit_design_review`.

Each finding names the `target_key` it examined (a flow, step, Area, service,
container, Decision, stream, pool or C4 relationship of `reviewed_revision`),
its `status`, a `title` (at most 200 characters) and the `skeptic_view` (at most
1,200 characters):

| `status` | Meaning |
| --- | --- |
| `needs_decision` | A failure mode or tradeoff the user must settle: it blocks agreement until a Decision that declares `AddressesFinding("<id>")` is settled or the user dismisses it with a reason. |
| `model_reviewed` | An area the Skeptic examined and found sound. It is a model's judgment, never a compiler's verification. |

Highbay numbers new findings `finding_01`, `finding_02`, …. A finding with the
same `target_key` and `title` as an earlier one updates it instead. Findings
always land on the latest revision: when `reviewed_revision` is older, a
finding whose target changed since is marked `stale_target`, and the status
does not advance. A review of the exact latest revision sets `skeptic_status`
to `reviewed`, or `same_model_family` when the Architect and the Skeptic run
the same agent family (or only one family is installed). On an agreed card
with no proposed revision, new findings are held for the next revision and
the card in force does not change.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `forbidden` (`403`) | The card belongs to another owner. |
| `unprocessable` (`422`) | A blank `target_key`, `title` or `skeptic_view`; a `reviewed_revision` that is not a revision of this card; an incomplete Studio revision whose evaluation still blocks agreement or has no finished flow (historical intermediate revisions saved before complete-draft tracking retain their recorded target map); or a `target_key` that names nothing in `reviewed_revision`. |

#### `save_diagram_layout`

`POST /studio/layout`, the user only. **Input:** `change_id?`, `view_key`,
`view_layout_json` (the layout of one C4 view: element positions, relationship
bend points and deleted-route flags, at most 1 MiB). **Output:**
`SaveDiagramLayoutResult` (`layout_json`, `baseline_layout_dirty`).

Dragging on **System (C4)**. With `change_id`, the layout replaces that view's
layout on the card; merging the change commits it (see
[`merge_change`](#merge_change)). Without `change_id`, it goes to the
project's baseline layout in the state folder, and `baseline_layout_dirty`
becomes `true` until [`write_baseline_layout`](#write_baseline_layout) writes
it. `layout_json` is the repository's `diagram/layout.json` with the saved
layouts merged in, view by view and element by element.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | `change_id` names no card. |
| `forbidden` (`403`) | The card belongs to another owner. |
| `unprocessable` (`422`) | A blank `view_key`, or a layout that is not a JSON object of finite coordinates, bend-point lists and boolean deleted flags (`invalid view_layout_json for view "<view>": …`). |

#### `write_baseline_layout`

`POST /studio/layout/write`, the user only. **Input:** none. **Output:**
`WriteBaselineLayoutResult` (`path`: `diagram/layout.json`,
`baseline_layout_dirty: false`).

The Studio's **Write layout to diagram/layout.json**. Writes the saved
baseline layout, merged with the current file, into `diagram/layout.json` in
the project folder and clears the saved baseline. It does not commit: the
user commits the file.

| Refusal | When |
| --- | --- |
| `dirty_worktree` (`409`) | The project has tracked changes (`Commit or stash these tracked changes …`), or `diagram/layout.json` is untracked, changed or missing (`diagram/layout.json has uncommitted, untracked, or ignored working-tree changes; commit, stash, or remove it before writing baseline layout`). |
| `unprocessable` (`422`) | No layout change waits (`no unwritten baseline diagram layout changes exist`), Highbay is updating the project folder, or the server is stopping. |

### The Story

#### `refresh_story`

`POST /workspace/story/refresh`. **Input:** none. **Output:**
`StoryRefreshResult` (`op_id`, `state`, `snapshot_digest`, `draft_folder`,
`stories`, `eval_outcome`, `diagnostics`, `diagnostic`, `message`).

Reads the Architect's draft Go module in `.highbay-draft`, computes its
`snapshot_digest`, and starts, or reuses, an evaluation of its design. It
reads `go.mod`, `go.sum` when present, and the authored design files: the Go
files under `design/` (including `design/stories/` and `design/events.go`),
`services/<svc>/design/` and `diagram/`, plus the Markdown files under
`docs/design/`. Test files, hidden, `vendor` and `testdata`
folders and nested modules are left out; a system's evaluation also ignores
`*_gen.go` files. On the first `refresh_story` after the
user drops a build with [`drop_build`](#drop_build), Highbay remakes
`.highbay-draft` from the project folder and notes in `message` that edits made
before the drop are gone until a revision is saved.

When a draft path starts with `services/`, `diagram/`, `docs/` or
`design/stories/`, is `design/events.go`, or a `design/*.go` file uses
`story/pulse`, `Area(`, `Trigger(` or `Decision(`, the evaluation is the
system's [design evaluation](#design-evaluation) of all four parts; otherwise
it evaluates the Stories of a single design module. It answers at once with
`state` `running` or `succeeded`. There is one current evaluation per project,
kept in memory only: refreshing unchanged files returns it, and refreshing
changed files, or after a failure, replaces it. An evaluation has 5 minutes
and survives the caller disconnecting. A design that does not use the Story
language succeeds with `stories: []`. A system's evaluation that succeeds with
diagnostics reports `state: succeeded` with `eval_outcome:
succeeded_with_diagnostics` and the structured `diagnostics` (described under
[design evaluation](#design-evaluation)), so the Architect sees them before it
proposes or revises the change; `diagnostics` is empty when there are none.

| Refusal | When |
| --- | --- |
| `unprocessable` (`422`) | The project folder has no `go.mod` or was replaced; a draft file is not valid UTF-8 or cannot be parsed as Go; a Go file imports a package of the project that the draft does not hold (`…: imports <package>, which the draft does not hold: of the project's packages, a design imports only those under design/, services/*/design/ or diagram/, outside hidden, vendor and testdata folders and nested modules`); or `.highbay-draft` is a link or a file, not a folder. |
| `unavailable` (`503`) | The server is stopping. |

#### `get_story_refresh`

`GET /workspace/story/refresh`. **Output:** `StoryRefreshResult`.

Reads the current evaluation without starting one. `state` is `none` (none
since the server started; call `refresh_story`), `running`, `succeeded` with
`stories` (each Story's `name`, `description`, `actors` and `flows`, with
`complete`, `steps` and open `questions`), or `failed` with a `diagnostic`.
Pass a succeeded `op_id` as `story_refresh_op_id` to
[`propose_change`](#propose_change) or [`revise_change`](#revise_change).

`stories` is a summary. For a causal flow it lists only the trunk steps,
each as `start` (the trigger), `outcome` (a step marked `AsOutcome()`) or
`step`, and leaves out branch steps, Areas, examples and Decisions. The
full causal design is in [`get_studio_snapshot`](#get_studio_snapshot).

When a design file imports the Story language but the draft's `go.mod`
does not require `github.com/goadesign/highbay/story`, the `diagnostic` of the
failed evaluation also names the step: “`In the folder that holds that
go.mod, run: go get github.com/goadesign/highbay/story@<version>, then try
again.`” The version is the one Highbay's own `go.mod` requires. The Architect runs
the command in its draft, whose `go.mod` was evaluated. A project made by
`highbay init` or `init_project` already requires the module.

#### `update_draft`

`POST /workspace/draft/update`. **Input:** none. **Output:**
`DraftUpdateResult` (`draft_folder`, `taken`, `merged`, `to_correct`).

The Architect brings design changes from the project folder into `.highbay-draft`
(making `.highbay-draft` first when missing, as [`refresh_story`](#refresh_story)
does) without running an evaluation. Call it before drafting each new change,
such as after the user merges a passed build, and whenever a design file
changed in the project folder outside Highbay (after committing an outside design
change when a build or verification reports `design_changed_outside`).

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
    replacements.`).

The Architect fixes entries whose `folder` is `draft_folder` inside the result's
`draft_folder`. For an entry whose `folder` is `project_folder`, it tells the
user what to correct there and waits; it never edits the project folder. It
calls `update_draft` again until `to_correct` is empty, then calls
[`refresh_story`](#refresh_story).

| Refusal | When |
| --- | --- |
| `unprocessable` (`422`) | The project folder was replaced; `.highbay-draft` is a link or a file rather than a folder, its `.gitignore` has no Highbay draft marker, or its provenance is missing; the draft or provenance changed while Highbay first made the draft; the draft's or project folder's `go.mod` is missing, or a `go.mod`, `go.sum` or design file there is not regular, cannot be read or is not valid UTF-8; or a design file in the project's current commit cannot be parsed as Go or is a link or submodule. The message names the file or folder and who corrects it. The Architect corrects its draft, or asks the user to correct the project file (and commit a correction to committed design), then calls again. |
| `conflict` (`409`) | The project's commit, the draft, the project files or the design provenance changed while preparing the update (`The project's commit changed while preparing the draft update; call update_draft again.` or `The draft, project files or design provenance changed while preparing the update; call update_draft again.`). |
| `unavailable` (`503`) | The server is stopping. |

<a id="design-evaluation"></a>

### Design evaluation

A *system* is one repository, one Go module, that holds its services under
`services/<svc>/`. Its design has four parts, which Highbay evaluates
together when the Architect refreshes the draft ([`refresh_story`](#refresh_story)),
when a build starts or advances its base commit, and when
[`get_studio_snapshot`](#get_studio_snapshot) reads the repository's design.
A Change Card keeps the evaluation of the draft it was made from. The
[Story language reference](../story/README.md) defines the Story and Pulse
functions.

| Path | What it holds | Who writes it |
| --- | --- | --- |
| `go.mod`, `go.sum` | The system's module. | The Architect; Builders add runtime requirements with [`update_dependencies`](#update_dependencies). |
| `design/` | The root Goa API and shared types; `design/stories/` holds the Story (`Story`, `Area`, `Flow`, `Trigger`, `Happens`, `Reaction`, `Branch`, `After`, `When`, `Example`, `Decision` and its options' structural changes); `design/events.go` holds Pulse streams and worker pools (`story/pulse`: `Stream`, `Event`, `Pool`, `Job`). | The Architect |
| `services/<svc>/design/` | Each service's Goa service, Goa-AI agents and MCP declarations. | The Architect |
| `diagram/` | The C4 model (`goa.design/model`), such as `diagram/model/model.go`; generation adds `diagram/design.json`, and `diagram/layout.json` holds the saved diagram layout. | The Architect; the layout from the Studio |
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
3. **C4 model.** Each Goa service is bound to exactly one C4 container that
   names it (the service passed to `Container(…)`; the container's key may
   differ); each relationship with `Calls` names operations that service mounts
   over the relationship's `Transport`, and a client relationship can be
   generated (see [`highbay gen`](#highbay-gen)).
4. **Story.** Each Area's `InContainer` names a container; keys are unique;
   each step's `Calls`, `Publishes`, `Dispatches` and `Processes` name declared
   operations, streams and pools and have a C4 relationship; `ByAgent` and
   `RequiresConfirmation` match the agent's tools.
5. **Design doc.** `docs/design/index.md` exists and is not empty, each
   service has `docs/design/<svc>.md` holding `@service:<svc>`, and every
   `@service`, `@method`, `@event`, `@client` and `@flow` reference names
   something the design declares.

The outcome is `succeeded` (no diagnostic), `succeeded_with_diagnostics` (the
design compiles, and the parts disagree somewhere), or `failed` (Go or DSL
errors). Each diagnostic has a `code`, a `message` and, when known, the
`file`, `line`, `flow_key` and `target_key`:

| `code` | Meaning | Example message |
| --- | --- | --- |
| `compile_error` | The design does not compile or evaluate. | The compiler's or generator's message. |
| `unresolved_key` | A key names nothing declared, or is declared twice. | `Step "<step>" in flow "<flow>" refers to undeclared <kind> "<key>".` |
| `missing_c4_edge` | A call has no C4 relationship, or the relationship cannot have a generated client. | `Step "<step>" in flow "<flow>" needs a Model relationship for "<key>".` |
| `option_mismatch` | A revision does not make the structural changes of the Decision option the user chose. | `decision "<key>" option "<label>": AddsContainer("<key>", "<kind>") was not applied: container "<key>" is absent` |
| `missing_doc_anchor` | A design doc reference names something the design does not declare. | `<file>:<line> references @<kind>:<target>, which is not declared in the evaluated design` |
| `missing_service_doc` | The overview or a service's specification is missing or unbound. | `service "<svc>" has no specification file at docs/design/<svc>.md` |

A design may hold diagnostics while it is drafted: a Story can evaluate before
its services or containers exist. The [agreement gate](#agreement-gate)
decides which diagnostics block agreement.

When evaluation or generation cannot start, its message names the failed
phase and the step that fixes it: `Run highbay up -protobuf -yes, then
generate the module again.` for a gRPC design without the pinned protobuf
tools; `In the folder that holds that go.mod, run: go get
github.com/goadesign/highbay/story@<version>, then try again.` when a design
imports the Story language that its `go.mod` does not require; and `target
module dependencies are older than System Studio requires (…); run:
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
`InitProjectResult` (`dir`, `module_path`, `service_name`, `commit`).

Creates the same system as [`highbay init`](#highbay-init), blank unless
`worked_example` is `true`; `service_name` is its one service's name, the last
element of `module_path`. It runs `go mod tidy`,
`go vet ./...` and `go test ./...` in both modules. The server saves
`Initial scaffold` with its Git identity and makes the starter its active
workspace. With an MCP `progressToken`, the server reports each phase.

Omit `module_path` to derive `example.com/<service>` from the target folder's
name (lowercased ASCII letters and non-leading digits up to 48 characters,
appending `svc`—clamped to 48 characters—for `main`, a Go keyword, a `vN`
module-version suffix or a reserved module path name, and falling back to
`example.com/app` when the name has no ASCII letter). When supplied,
`module_path` must be at least three characters (`400` when shorter) and end in
a valid service name.

Pass `dir: "."` (or omit both `module_path` and `dir`) to initialize the bound
folder in place. When `module_path` is given and `dir` is omitted or empty,
Highbay creates a child folder named for the service. A named child must match
`^[a-zA-Z0-9][a-zA-Z0-9._-]*$` and cannot start with `.highbay`. In-place mode
preserves existing unrelated files, notes (including `README.md` and
`prompt.txt`, keeping an existing `README.md` outside the starter commit), and
unrelated symlinks; it refuses a folder that already holds a Go or Highbay
project entry (`go.mod`, `go.sum`, `go.work`, `go.work.sum`, any `*.go` file,
`.git`, `.gitignore`, any `.highbay*` entry, `AGENTS_QUICKSTART.md`, `cmd`,
`design`, `diagram`, `docs`, `eval`, `gen`, `internal` or `services`) or an
entry at a path the starter generates. Every initialized project stores a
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
| `conflict` (`409`) | The workspace already holds a project or durable work based on it, the child destination exists, or the in-place destination contains an entry the operation cannot preserve. |
| `not_implemented` (`501`) | The `highbay` binary was built without an exact module version. Install a tagged or pseudo-versioned release, stop the running project server with `highbay stop` in the project folder (it keeps the version it started with, and a new `highbay` refuses to attach to an older server), restart the coding agent so its `highbay stdio` is the new build, then call `init_project` again. |

#### `generate_code`

`POST /workspace/generate`. **Input:** none. **Output:**
`GenerateCodeResult` (`files_written`, `warnings`).

A Builder refreshes the mocks of its slice service's external clients in its
own working copy (never in the project folder). The build's base commit
already holds the agreed design and all of the code generated from it, so a
Builder never regenerates the design. For each external client
`services/<service_key>/clients/<client>/`, `generate_code` reads the
Builder's `client.go` and writes
`services/<service_key>/clients/<client>/mocks/mock_gen.go`, using the base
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

Every call requires an open, undropped build in force with the Builder's
slice assignment read. It writes the mocks only; call
[`check_project`](#check_project) to build and test before committing. An
error means nothing was written; a warning means the mocks were written.

| Refusal | When |
| --- | --- |
| `no_build` (`409`) | No build is open, the open build was dropped, or the Studio build changes only flows or examples and has no Builder slice (`This Studio build updates Flows or Examples only and has no Builder slice to check.`). |
| `conflict` (`409`) | The open build is of an earlier revision (`in_force: false`); the user builds the agreed revision first. Also when every slice of the Builder's slot is already checked (`call wait_for_builder_assignment until sibling slices and tests finish, then run verify_change`), the Builder has no active slice (`generate_code requires an active service slice assignment. Call get_builder_assignment first.`), or the base commit has no import inventory or `go.mod` (`start the build again from the views page`). |
| `assignment_unread` (`409`) | The Builder has not read the open build's assignment, or its current slice; call `get_builder_assignment` first. Also after a failed verification reopened slices for repair. |
| `copy_off_branch` (`409`) | The working copy is not on its slice's branch `highbay/build-<n>-<service_key>`, has a Git operation in progress, or, when the base commit moved, holds uncommitted files or could not be rebased onto the new base without conflict (the message then says to run `git rebase <base branch>`). The message names the branch and the files. |
| `working_folder_missing` (`409`) | The Builder's working folder is missing or not a directory. |
| `working_copy_busy` (`409`) | Another operation is using the Builder's working copy; call again when it ends. |
| `unprocessable` (`422`) | The working copy's module cannot be opened or read, the base commit's inventory does not list the service, or a client interface cannot be used to generate its mock (for example, a mock path held by a hand-written file). |
| A server fault (`500`) | Mock generation fails for another reason; the message states the failed phase and says to call `generate_code` again. |

#### `check_project`

`POST /workspace/check`. **Input:** none. **Output:** `CheckProjectResult`
(`op_id`, `passed`, `message`).

Builds and tests the Builder's slice in Linux containers, without changing
its files, as described [below](#check_project-on-a-slice). The server copies
the files (leaving out `.git` and `.highbay*`, never following a link) into a
private folder, then runs the module in two Linux containers from
`golang:1.27.3`: first preparing dependencies with your `GOPROXY`,
`GOSUMDB`, `GOPRIVATE`, `GONOPROXY`, `GONOSUMDB` and `GOINSECURE` and no
credentials, then testing with no network. Dependency preparation omits package
names so they cannot displace Go's errors from the failure message. A helper process, `highbay
check-run`, owns the containers and finishes removing them even when the call
is canceled or the server stops. `passed` is true only when the tests
pass. `message` (at most 16 KiB) names the first failure; read the full
output with [`read_check_output`](#read_check_output). When the message says
`go.sum` needs entries or `go.mod` needs an update, call
[`update_dependencies`](#update_dependencies).

<a id="check_project-on-a-slice"></a>

**On a Studio slice**, `check_project` is also how a slice becomes checked:

1. It moves a clean working copy to the build's latest base commit when the
   base advanced (see [`update_dependencies`](#update_dependencies)).
2. It checks the root module only, never `eval/`, with `GOWORK=off`. It tests
   `./services/<service_key>/...`, every other root folder holding Go
   files except `services`, `eval`, `design`, `diagram`, `docs`, `skills`,
   `ui` and hidden folders, and the root package when it holds Go files, so
   it never tests another service. A clean copy
   is tested at its committed tree; a copy with uncommitted files is tested
   as it is.
3. Before testing, it fails the check when `go.mod` differs from the base
   commit's (`go.mod: differs from the Studio base generation. Revert direct go.mod edits or use update_dependencies before checking again.`),
   when the module holds another `go.mod` outside `eval/`, a `go.work` or
   `go.work.sum`, or a symbolic link that leaves the module, dangles or
   loops, or points at Go source, module files, reserved Go folders or
   `.git` (a relative link that stays inside the module and points at other
   files is allowed).
4. After downloading dependencies, it runs the [import check](#import-check)
   for the slice's service against the base commit's inventory, then `go test`.
5. It records the verdict on the slice. The check also fails when the slice's
   commits change files the Builder does not own: only hand-written files
   under `services/<service_key>/` are its own, never
   `services/<service_key>/design/`, `services/<service_key>/cmd/<service_key>/main.go`,
   `*_gen.go` files, generated internal client packages or Go module files.
   The message names the paths and how to restore them. A failed check
   sets the slice to `needs_changes` with its `findings`; a later passing
   check of uncommitted files clears them and returns the slice to
   `active` without sealing it.
6. A passing check of a clean slice branch that descends from the current
   base marks the slice `checked` at that commit (`slice_commit`). A passing
   check with uncommitted files records nothing: the message asks the
   Builder to commit and check again.
7. When every slice is checked, Highbay merges the slice commits onto the
   base commit, in service-key order, into one assembled commit on
   `highbay/build-<n>` (`assembled_commit` in the
   [assignment](#list_builder_assignments-and-get_builder_assignment)). The
   message then says `Verified slice <service> at <commit> and assembled
   candidate commit <commit> on highbay/build-<n>.`; otherwise it says the
   slice waits for its siblings. Highbay assembles before it saves the
   last slice as checked, so when the assembly fails the call fails, the
   slice stays `active`, and calling `check_project` again retries it. When a queued slice is waiting, the
   message names it and asks the Builder to call `get_builder_assignment`.

The project retains downloaded modules and toolchains in its private
`check-modcache/` directory across checks, dependency updates and server
restarts. Only dependency preparation and tidy may write this cache. Test
containers mount it read-only, with `GOPROXY=off` and no network; their compiler
cache, home and temporary files stay private to each command. Every call still
loads the current module manifests and runs the tests. Cached downloads
do not supply missing or replace incorrect `go.sum` entries.
Go checks recorded download identity; reuse does not rehash extracted cached
files or authenticate changes made by other same-user host programs. Operation
cleanup never removes the retained directory. Projects keep separate caches.

| Refusal | When |
| --- | --- |
| `no_build` (`409`), `assignment_unread` (`409`), `copy_off_branch` (`409`), `working_folder_missing` (`409`), `working_copy_busy` (`409`) | As for `generate_code`. |
| `conflict` (`409`) | On a system's build: every slice assigned to this Builder's slot is already verified at the current base generation (wait for the sibling slices and the tests, then call `verify_change`); for `update_dependencies`, also when the open build or the shared base changed while dependencies were resolved (read the current assignment, then retry). |
| `unprocessable` (`422`) | The Builder's working folder has no Go module. |
| `unavailable` (`503`) | `docker` is missing, the engine does not answer or is not local, or the image cannot be pulled. Start Docker and call again: the server looks Docker up on every call. An engine other than the default needs `DOCKER_HOST` or the Docker context in the server's environment. |
| An error naming a path or a container | The files changed while they were copied, or a container's removal could not be confirmed (`docker rm -f <name>`). The server checks again at every stop and start. |

<a id="import-check"></a>

#### The import check

In a system, each service reaches another only through the client package
that generation writes for their C4 relationship. Highbay checks this on
every slice's `check_project` (that service's code) and before every
verification and live start of a build (all services), against the base
commit's `gen/highbay_imports.json`. Each rule produces a finding that names
the package and file:

| Code under `services/<svc>/` that | Finding |
| --- | --- |
| Belongs to no service of the design | `package belongs to a service absent from the system design` |
| Sits directly in `clients/` | `client source must belong to a declared client package` |
| Sits in `clients/<pkg>/` for a client without a C4 relationship, or beside the client and its `mocks/` | `client package "<pkg>" has no declared C4 relationship`, `client packages may contain only the client and its generated mocks` |
| Adds a hand-written file to a generated (non-external) client, or to a `mocks/` package | `internal client packages contain only generated source`, `the mocks package contains only its generated mock` |
| Imports another service's packages | `imports <package> from another service. Call it through services/<svc>/clients` |
| Imports a design package (`design/`, `diagram/`, `services/*/design/`) outside design code | `imports authored design package <package>. Runtime code uses the generated contract` |
| Imports generated code outside the service's own contract and its shared types (the service's `cmd/<svc>` and its generated clients may) | `imports generated package <package> outside this service's contract. Use a declared client` |
| Imports any other package of the module outside the service | `imports module package <package> outside this service's directory and generated contract` |
| Imports a service, design or generated package from a `testdata`, `vendor`, hidden or `_`-prefixed folder | `imports <package> from a directory intended for fixtures or ignored source` |
| Imports `goa.design/pulse` directly (outside the generated wiring) | `imports <package> directly. Use the service's generated Pulse client` |
| Has a client whose exported signatures use generated types | `exposes generated type <type>. Define the client-facing type in this package` |
| Has an external client's mock that no longer matches its `client.go` | `external client mock is outdated. Run generate_code before checking again` |
| Declares a client whose package is missing | `declared client package is missing` |

#### `update_dependencies`

`POST /workspace/dependencies`. **Input:** none. **Output:**
`UpdateDependenciesResult` (`op_id`, `files_written`, `message`).

Resolves the Go requirements and checksums of the Builder's working copy in
the same kind of private copy and containers as `check_project`, with
network and `GOWORK=off`. A module of the copy other than the root runs
`go mod tidy`, and only its `go.mod` and `go.sum` files whose bytes changed
are written back. Without stored verification settings, `eval/` belongs to
the Tester and is left out (`Left test module eval out (tests belong to the
test writer)`). A file that is a symlink, or that someone edited during the
call, is not written, and `message` says why. Files are written one at a
time, so a stopped call can leave a module with its updated `go.mod` and its
earlier `go.sum`; `message` lists each file written and not written.
Refusals are those of `check_project`.

For the slice's root module, Highbay resolves the root requirements and
checksums using the Builder's service files (adding what the slice's
packages need, never running `go mod tidy` on the root). It checks the
proposed changes against the agreed design and commits them to a new shared
base commit for all slices, `highbay/base-<n>-g<k+1>`, which changes only the
root `go.mod` and `go.sum`. A clean working copy moves to the new base and
reports its changed manifests in `files_written`. A working copy with
uncommitted edits keeps its files. Commit the intended service changes, set
other edits aside, and call `check_project` or `get_builder_assignment` to
move it to the new base. Other Builders' active slices move on their next
call; checked slices are replayed onto the new base and checked again, and a
slice that no longer passes returns to the queue with a finding.

The new base may only add runtime requirements. Highbay refuses, with
`unprocessable`, a change of the module path; a removed or lowered `go`
directive (raising it is allowed); a changed `toolchain`, `godebug`,
`exclude`, `retract`, `tool` or `ignore` directive; a removed or downgraded
requirement (another service may use it); an added, changed or duplicate
`replace`; a change to the design's own module versions
(`update_dependencies may add runtime libraries only and cannot alter design/framework module versions (DesignDeps changed). Ask the Architect to revise the Change Card if design dependencies must change`);
or a change to generated contract files.

#### `read_check_output`

`POST /workspace/check/output`. **Input:** `op_id`, `cursor?`. **Output:**
`CheckOutputPage` (`text`, `next_cursor`, `captured_bytes`,
`dropped_bytes`).

Returns one page, at most 16 KiB of valid UTF-8, of the output a
`check_project` or `update_dependencies` operation captured. Omit `cursor`
for the first page and pass `next_cursor` for the next; it is absent at the
end. Each operation keeps at most 64 MiB; `dropped_bytes` counts the rest.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No output exists for `op_id`. |
| `unprocessable` (`422`) | The cursor is malformed or belongs to another operation. |

### Architecture

#### `preview_architecture`

`POST /changes/preview`. **Input:** `change_id`, `request_revision`.
**Output:** `ArchitecturePreviewResult`.

Returns the architecture saved with the revision that `request_revision`
names: the revision in force, whether it is confirmed or still awaiting
confirmation, or the revision proposed beside a confirmed change. The user
reads it before confirming, because confirming queues the change to build.
The architecture is the one the [`refresh_story`](#refresh_story) operation
the Architect proposed or revised with evaluated: the C4 `containers` and
`edges`, `agent_policies`, and `tools` with their `input_binding`. It reads
and evaluates no file. It reports what the design declares; it does not
compare it with the change. A tool's `requires_confirmation` shows a design
declares a confirmation gate, not that the application delivers it.
The Incidents example's `commander` service implements one: its rollback
waits until the on-call engineer answers through `confirm_mitigation`.
For a system, [`get_studio_snapshot`](#get_studio_snapshot) gives the full
evaluated design: flows, Decisions, service contracts and the C4 model.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | `request_revision` names neither the revision in force nor the proposed revision, for example a proposal another proposal replaced. |
| `unprocessable` (`422`) | The revision holds no saved architecture (the Architect calls `refresh_story`, then `revise_change` with its `op_id`), the design declares no Goa API or service container, or an agent declares no positive `TimeBudget` and `DefaultCaps(MaxToolCalls)`. |

#### `diff`

`POST /diff`. **Input:** `old` and `new` (`DesignSnapshot`). **Output:**
`DiffResult`. Compares two design snapshots as [`highbay diff`](#highbay-diff)
does.

### Live target and model connection

A live target is the one running copy of the application the server builds
from a commit, so the Builder can try prompt wording with
[`draft_override`](#draft_override). Its program follows the
[live target prompt contract](#live-target-prompt-contract).

#### `start_live_target`

`POST /live-target`. **Input:** `change_id`, `candidate_commit` (a full commit ID).
**Output:** `LiveTargetResult` (`candidate_commit`, `url`, `message`).

Checks the owner's confirmed change and builds the candidate as verification
does. Without stored verification settings, the current revision must have a
build whose tests Highbay accepted, and a model must be chosen under `Model` in the
Studio's **Try it live**. The candidate's programs come from `candidate_commit`; the generated test
program comes from the accepted tests commit and starts them with `--live`.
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
`stop_live_target`, a later accepted start, its own exit or the server's stop;
building continues if the caller disconnects.

| Refusal | When |
| --- | --- |
| `not_found` (`404`), `forbidden` (`403`) | The change does not exist or belongs to another owner. Take `change_id` from the Builder's assignments. |
| `conflict` (`409`) | The change is not confirmed, the commit is not in the repository, or the project folder was replaced. Without stored verification settings, a candidate that changes hand-written files of the test module or shares no history with the accepted tests is also refused. Follow the named user or builder step; after restoring and committing the test module, retry the intended verification or live-target start. |
| `no_build` (`409`), `tests_not_accepted` (`409`) | Without stored settings, the current revision has no build or its tests are not accepted. The message names who acts; the Builder waits for that step before verifying or starting again. |
| `no_test_layout` (`409`) | The required starter test layout is missing; follow the same layout step as verification. |
| `live_target_failed` (`422`) | Building or starting failed. For written tests, fix the candidate's startup or tell the user so the Tester can correct and report its acceptance package. If the earlier target's processes could not be confirmed stopped, stop and start Highbay before another start. |
| `live_target_unavailable` (`501`) | The server is stopping, or a written-tests project has no model choice. The message names whether to start Highbay again or have the user choose a model (`No model is chosen for a written-tests live target. Ask the user to choose a model under Model in Try it live on the views page, then call start_live_target again.`). |

#### `stop_live_target`

`DELETE /live-target`. **Output:** `StopLiveTargetResult` (`stopped`,
`message`).

Stops the live target and discards its drafts; `stopped` is `false` when none
ran. If an ended observation remains, it clears that notice and says no
process was running. A process stop is attempted once.

| Refusal | When |
| --- | --- |
| `live_target_stop_failed` (`500`) | Its processes or folder could not be confirmed stopped; stop and start Highbay. A later stop reports the same. |

#### `get_live_target`

`GET /live-target`. **Output:** `LiveTargetStatus`.

`live_target.state` is `none`; `starting` (`candidate_commit`, `since`),
which cannot be stopped until the start finishes; `running`
(`candidate_commit`, `url`, `started_at`, `prompts`: each accepted
draft's `service_key?`, `prompt_id`, `version` and `accepted_at`, never its
text, and, for a multi-service target, `services`: each service's
`service_key`, loopback `url` and `available_prompts`);
`ended` (`candidate_commit`, `started_at`, `ended_at`, `message`); or
`not_confirmed_stopped` (`candidate_commit` and a `message` naming the step:
stop and start Highbay). An unexpected ending is published only after confirmed
process cleanup. Its message states that the exact cause is unavailable and
names the Builder's recovery step; it exposes no address, key, provider
settings, prompt drafts or logs. That one observation survives reads and page
reloads until a successful explicit Stop, an accepted replacement, or the
server's restart. It is not durable history. A read changes and saves nothing.

#### `draft_override`

`POST /sandbox/draft`. **Input:** `target_kind` (`prompt_template` or
`compiled_rule`), `service_key?`, `prompt_id?`, `new_content`. **Output:**
`DraftOverrideResult`.

Sends prompt text to the running live target. An accepted `prompt_template`
draft answers `applied_in_store: true` with the `prompt_version` the target
returned. A `compiled_rule` change is never applied and needs no target: it
answers `applied_in_store: false` and `requires_rebuild: true`, with a
`message` saying that the rule needs a Go rebuild and verification.

On a multi-service target, Highbay sends the draft to the service that
registers `prompt_id`. `service_key` chooses the service; it is required only
when several services register the same prompt.

| Refusal | When |
| --- | --- |
| `no_live_target` (`409`) | No live target runs; call `start_live_target` first. Nothing changed. |
| `prompt_not_found` (`404`), `invalid_prompt` (`422`) | The target refused the text; its prompt is unchanged. On a multi-service target, also: no service registers the prompt, `service_key` names no running service or one without that prompt, or a single-service target received a `service_key` (`prompt_not_found`); or several services register the prompt and `service_key` is omitted (`invalid_prompt`: `prompt "<id>" is registered by multiple services (<services>); pass service_key to choose which service to update; nothing changed`). Nothing changed. |
| `target_rejected_credential` (`502`) | The target refused the server's key; start it again. |
| `live_target_ended` (`409`) | The target ended unexpectedly before this call, or stopped during the update. The former changes nothing and names the Builder's recovery step; during an update it may or may not have applied the text. |
| `update_not_confirmed` (`502`) | The target did not answer, so it may or may not have applied the text; send it again. |

#### `configure_model`

`POST /cp1/model`. **Input:** `provider` (`anthropic` or `openai`) with
`model_name`, or `gateway_addr` alone. **Output:** `ModelConfigResult`.

The user's **Use this model** in the Studio's **Try it live**. It chooses, without a restart,
the model that live targets started afterwards receive: a direct provider,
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
variable name to value. **Output:** `ModelSettingsResult` (`held`: each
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
| `forbidden` (`403`) | Any caller but the management credential. |

### Verification and approval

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
`request_revision`, `candidate_commit`. **Output:**
`VerificationStatusResult`.

The Builder asks the server to verify its commit for the agreed revision. The
server accepts the run into a run directory and answers at once with
`state.type == "running"`. A separate supervised process carries the run out
and outlives the call and server restarts; read it with
[`get_verification`](#get_verification).

Which tests run depends on the project:

| The project has | Tests that run |
| --- | --- |
| No stored verification settings | The tests Highbay accepted for the user's build of this revision, at their tests commit (`get_build` shows `tests.state == "accepted"`). The run builds the application's programs from `candidate_commit` and the test program `eval/gen/cmd/<system>-evals` from the tests commit, both read from Git, never from working files; `<system>` is the last element of the root module path. In a system, the programs are `./services/<svc>/cmd/<svc>`, one for every service the build's base commit lists in `gen/highbay_imports.json`, and each must exist in the candidate. Both commits need `go.mod` and `eval/go.mod` for `<module>/eval`, and the tests commit the generated test program. |
| Stored verification settings | The evaluator the settings name, at their `suite_commit`, starting the binaries the settings name. The change's open, undropped build of the agreed revision is still required for the Builder's working copy and branch. |

On a Studio build, `candidate_commit` must be the build's assembled commit
(`assembled_commit` in the Builder's assignment; on a build that changes only
flows or examples, the base commit `g0`), and it must pass these contract
checks, which [`start_live_target`](#start_live_target) runs too (where a
design changed outside Highbay is refused as `conflict`):

<a id="studio-candidate-checks"></a>

| Check | Refused (`409`, `conflict` unless named) when |
| --- | --- |
| No Go workspace | The commit holds a `go.work` or `go.work.sum` (`Studio builds forbid committed Go workspace files so module isolation holds`). |
| Design history | At the candidate's merge base with the project's commit, a design file is not a version the revision was made from: it was changed outside Highbay (`design_changed_outside`). |
| Base commit | Its `design/`, `diagram/`, `gen/`, `services/<svc>/design/` or `docs/design/` differ byte for byte from the current base commit's, or a symbolic link stands at one of those roots (`candidate commit <commit> differs from the build base in immutable design or contract files (…). Restore those files from <base>, then check the corrected slices and use the assembled commit`). |
| Design dependencies | Evaluated with its own `go.mod` and `go.sum` under `GOWORK=off`, the design no longer compiles or resolves other design module versions (`Studio builds allow adding runtime libraries only while preserving design module versions`). |
| Import check | The [import check](#import-check) of all services finds a violation (`… violates Studio package boundaries (…): fix the forbidden imports or external client mocks and verify again`). |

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
| `no_build` | No build is open, the open build belongs to another change or is of another revision (named), the user dropped the build, or the build was started without a Tester while verification settings were stored and they have since been removed. The user builds again. |
| `build_branch_mismatch` | `candidate_commit` is not on the open build's branch `highbay/build-<n>`, does not descend from the project commit the build started from, is that commit itself, or holds commits from another build's branch. |
| `design_changed_outside` | A design file at `candidate_commit`'s merge base with the project's commit was changed outside Highbay. |
| `tests_not_accepted` | Highbay has not accepted the build's tests. The message names their state (assigned, reported, needs changes, could not run) and who acts next, and ends with the Builder's own step, for example `the tests of this build are not accepted; their state is reported: Highbay is checking the test writer's report; your step: call wait_for_builder_assignment until the tests are accepted; then read get_builder_assignment and verify or call start_live_target again`. |
| `no_test_layout` | A commit lacks the layout, naming what is missing (in a system, also a service's `./services/<svc>/cmd/<svc>`): the Builder fixes its commit, or the Tester reports again for the tests commit. Also an accepted tests commit the repository does not hold (the Tester reports again, or the user builds again), and a project folder in no Git repository (make it one and commit). |
| `conflict` | The card is not confirmed or `request_revision` is stale; on a Studio build, not every slice is checked and assembled (`Not all Studio service slices are verified and assembled yet; finish check_project on every slice before calling verify_change.`), `candidate_commit` is not the assembled commit (`… read get_builder_assignment and pass assembled_commit`), or a [contract check](#studio-candidate-checks) fails; Highbay is using the Builder's working copy (call `verify_change` again when that operation has ended); `candidate_commit` is not in the repository (commit it and try again) or shares no history with the project's current commit; without stored verification settings, `candidate_commit` changes hand-written files of the test module since the last commit it shares with the accepted tests commit (`eval/gen/...` and `eval/AGENTS_QUICKSTART.md` excluded; the message names up to 20 files, notes on `eval/go.mod` changes that renaming the service module is the user's to do on their own branch between changes, and gives the `git restore` or `git rm -f` command to restore or remove them and commit again) or shares no commit with the accepted tests commit (build the change again from the project's current commit, then read the new assignments and verify again); or the project folder was replaced after the server started (stop and start Highbay). |

`not_found` (`404`) means no card has this `change_id`. On a system's build,
`forbidden` (`403`) means the caller is not a Builder registered for the open
build (`caller is not a registered Builder worker for the open Studio build`).

#### `get_verification`

`GET /verifications/{run_id}`. **Output:** `VerificationStatusResult`.

Reads one run, whatever happened to the card since. It returns
`change_id`, `request_revision`, `candidate_commit`, `suite_commit`,
`accepted_at`, `test_source`, `inputs_current`, and `state`. The state's
`type` names the outcome and its `value` holds these fields:

| `state.type` | Fields of `state.value` |
| --- | --- |
| `running` | `started_at` |
| `completed` | `suite_id`, `environment` and the Builder view of the `report`, in which hidden scenarios appear only as `holdout-N` |
| `not_completed` | `kind` (`execution_failed` or `interrupted`), `stage` (`checkout`, `build`, `describe`, `suite`, `report` or `supervise`) and a `summary`; the full output stays in the run directory's `executor.log` |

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
Agents never receive this path. The Studio's **Verification evidence** shows
it under `Binaries`.

Every `VerificationStatusResult`, including the start and list responses,
carries required `inputs_current`. It uses the [change list
comparison](#list_changes) for that individual run: the agreed revision and
the tests a run of it would use. This observation may change while the saved
verdict and report stay fixed; it proves neither the current working tree
nor deployment or approval. Start observes the match before accepting work;
get and list observe it while reading current owned card and build records.
An authorized historical get with no current owned card still returns the
report with `inputs_current: false`. Unreadable current records fail the read
instead of returning a false match.

#### `review_verification`

`GET /verifications/{run_id}/review`. **Output:** `VerificationReviewResult`.
Only the user may call this read; agents use `get_verification`.

Returns the same run status and builder-safe report fields as
[`get_verification`](#get_verification), plus required `review`:

| Field | Meaning |
| --- | --- |
| `story_context.state` | `recorded`, with the accepted build's number, start time and agreed `stories`; or `not_recorded` when the run has no saved Story context. A recorded empty Story remains `recorded`. Later revisions never replace this snapshot. |
| Recorded context's `mapping.state` | `mapped`, with `required_tests` naming each finished flow's exact generated scenario and hook; or `not_recorded_for_evaluator`, because an operator evaluator records no relation between its tests and Story flows. Unknown mapping does not prove an untested flow. Draft flows remain in the Story and require no test. |
| `approval.state` | `available`, `blocked` with the owner's `reason`, `recorded` with the current saved approval, or `unverified` with the saved approval and the reason its release artifacts could not be checked. |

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

#### `list_verifications`

`GET /changes/{change_id}/verifications`. **Output:**
`VerificationListResult` (`change_id`, `runs`).

Every run of the change, newest first by `accepted_at` (ties by `run_id`),
including runs of earlier revisions, each as `get_verification` returns it.
The Tester may list only the runs of a change it has an assignment for;
any other change is refused as `forbidden` (`403`). `not_found` (`404`) means
no card has this `change_id`.

#### `approve_merge`

`POST /changes/approve`. **Input:** `change_id`, `request_revision`,
`candidate_commit`, `report_digest`. **Output:** `ChangeCardResult` with
`approval`.

The user's approval of a passed run. The server takes the
tests commit from the plan for that revision: the commit Highbay accepted for
the build, or the `suite_commit` of the stored verification settings. It
loads the full report from the project's report store, derives it again from
its evidence, and checks that it passed and ran those tests against
`candidate_commit` for `request_revision`. When promotion settings are
stored, it also measures the release binaries in
`<release_dir>/<candidate_commit>/`; without them, the approval records no
release binaries. Then it saves the approval, after checking that the
revision and its accepted tests did not change meanwhile. The approval names
two commits: `candidate_commit`, the Builder's commit on `highbay/build-<n>`
(for a system, the assembled commit, which every slice must still match),
and `suite_commit`, the tests commit on `highbay/tests-<n>` (or the stored
evaluator's commit), with `test_source`. Approval records permission to
merge; it changes no branch. The Studio approves through
[`approve_and_merge`](#approve_and_merge), which records the approval exactly
as this operation does and then merges; see [`merge_change`](#merge_change)
for the separate merge.

| Refusal | When and the step |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | The card is not confirmed, `request_revision` is stale, or the accepted tests changed while approving (approve again). |
| `no_build` (`409`) | The change has no open, undropped build of the agreed revision, or a builder-only build lost stored verification settings; the user builds again. |
| `build_branch_mismatch` (`409`) | `candidate_commit` is not on the open build's branch `highbay/build-<n>`, does not descend from the build's starting commit, is that commit itself, or holds commits from another build's branch. |
| `tests_not_accepted` (`409`) | Highbay has not accepted the build's tests. The message, which the user reads, names their state and who acts next, naming the Builder rather than instructing it, for example `the tests of this build are not accepted; their state is reported: Highbay is checking the test writer's report; the builder verifies again after its verdict`. |
| `unprocessable` (`422`) | For a system, `candidate_commit` is not the build's current assembled commit (`… is superseded or not assembled for Studio build base generation g<k>: verify the current assembled candidate, then approve that run`). The report did not pass, does not follow from its own evidence, was made for another candidate commit or another revision than the ones named, or ran tests at another commit than the tests chosen for the revision. For other tests the message names both commits and ends with the step `the builder verifies the candidate again; then approve that run`. |
| `unprocessable` (`422`) | Promotion settings are stored and a release binary is missing, unreadable or differs from the run's. The message names no folder path and ends with the step `publish the binaries the run built, whose folder the run's Verification evidence shows, into the release folder that the promotion settings name, in a folder named after the commit, or remove the promotion settings`: that folder is `<release_dir>/<candidate_commit>/`, and removing the settings is `highbay promotion remove`, then `highbay stop` and `highbay`. |
| `not_implemented` (`501`) | The server runs no verification. A server started by `highbay` always does. |

#### `merge_change`

`POST /changes/{change_id}/merge`. Only the user's browser session may call it,
to retry a merge that [`approve_and_merge`](#approve_and_merge) left blocked
after saving the approval. Send `request_revision`, `candidate_commit` and
`report_digest` from the current approval for that change, and
`target_branch`, the branch [`list_changes`](#list_changes) showed. The server
checks that the live approval, verification report, selected tests and open
build still match. It merges the candidate and, for written tests, the
accepted tests commit into the local branch checked out in the project, which
must still be `target_branch`. The server checks the branch and its tip again
immediately before each Git write. Git has no merge that names its target
branch, so a checkout that runs at the same moment as a write is outside this
check. An evaluator from stored verification
settings stays in its own repository. The success reply names the target
branch's own tip, read after the last write, and only once that tip holds
every approved commit; otherwise the merge is reported as unconfirmed with
`merge_conflict` and nothing is undone.

The local branch must have clean tracked files. Untracked and ignored files
may remain, and a file that would be overwritten blocks the merge. If any
step fails after Git starts changing the branch, the server attempts to
restore the original branch tip, index and tracked files and reports any
rollback failure. A successful response gives `branch` and `head_commit`.
Retrying the exact current approval after its work has already landed
returns the branch and its current tip without merging again. When the
change's card holds C4 layouts saved in the Studio, the merge then commits
`diagram/layout.json` with those layouts merged in, view by view (`Save C4
diagram layout for <change_id>`, by Highbay), unless the file already holds
them. Highbay stops
only the workers for that build. The team supervisor also stops them after
it observes a manual merge or a drop.

Server Merge refuses Git attribute files in the project, approved input trees,
or local, global or system attribute locations. It also refuses a configured
custom default merge driver, command hooks, and Git configuration stored in
or included from the working tree. These settings can run content handlers
while Git reads or merges the candidate. Use the page's manual merge
instructions for those repositories. Unused filter or driver definitions,
external configuration includes, installed filesystem hooks and commit
signing remain supported. The refusal leaves the branch and tracked files
unchanged; Highbay does not silently discard the configured behavior.

| Refusal | Recovery |
| --- | --- |
| `not_found` (`404`) | Find the owned change before merging. |
| `not_approved` (`409`) | Review and approve the current result for the open build. |
| `branch_changed` (`409`) | The project is no longer on `target_branch` when the merge starts or before one of its writes; the message names the branch. Review the change again; the page then shows the branch now checked out. |
| `detached_head` (`409`) | Check out the local branch that should receive the result. |
| `dirty_worktree` (`409`) | Commit or stash the tracked changes named in the refusal. |
| `working_copy_busy` (`409`) | Finish the other Git or Highbay operation, then retry. This includes a branch tip that moved while Highbay prepared the merge. |
| `merge_conflict` (`409`) | Read the Git and restoration outcomes. If Highbay names an unsupported Git configuration, review it and merge the approved commits manually. If another Git operation switched or moved the branch during the merge, Highbay undoes nothing, so that operation's work is kept, and the message says what was merged; inspect the branch before merging again. |

#### `approve_and_merge`

`POST /changes/{change_id}/approve-and-merge`. Only the user's browser session
may call it. It is the page's one final action on a passed result of the open
build. Send `request_revision`, `candidate_commit` and `report_digest` of the
passed run, and `target_branch` from [`list_changes`](#list_changes). The
server records the approval exactly as [`approve_merge`](#approve_merge) does,
then merges exactly as [`merge_change`](#merge_change) does and returns its
`branch` and `head_commit`.

An approval refusal returns `approve_merge`'s refusal and saves nothing. Once
the approval is saved, the merge runs to completion on the server even if the
browser disconnects. When the merge is refused, the approval stays saved and
the merge's refusal is returned; the page shows the result as approved with
the merge blocked, and retries with `merge_change` after the user resolves
the reason. Refusals are the union of both operations' tables above.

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

**Input:** the user agrees to a change, which queues it ([`confirm_intent`](#confirm_intent)),
and the build queue starts it in turn; or the user chooses **Build now** in
the Studio ([`start_build`](#start_build)).
**Who acts:** the server compares the agreed design with the design in the
project's current commit, the build's *starting commit*, to find the
services the change affects. It commits the build's first base commit,
`highbay/base-<n>-g0`, saves the build with the agreed revision's Story,
design, confirmed answers, examples and preserved behaviors, gives each
affected service a slice, creates the Builders' and the Tester's working
copies, and starts them. **What the user sees:** the Studio's build notice
counts the slices built and checked, and **Flows** and **System (C4)** badge
each service with its slice's state.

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
refused (see [`start_build`](#start_build)). With stored verification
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
Highbay commits the next generation, `highbay/base-<n>-g1`, and so on; every
slice moves onto the latest one.

**Slices.** Each affected service has one slice, worked on its own branch
`highbay/build-<n>-<service_key>`, which starts at the current base commit.
Highbay hands slices out in service-key order. A slice is `active` while a
Builder owns it, `queued` while it waits for one, `needs_changes` after its
last check failed, and `checked` once a
[`check_project`](#check_project-on-a-slice) of its committed branch passed.
When a Builder's slice is checked, its next queued slice becomes active on
the same Builder, which calls `get_builder_assignment` to switch to it. When
every slice is checked, Highbay merges them onto the base commit into the
*assembled commit* on `highbay/build-<n>`, which the first Builder verifies
with [`verify_change`](#verify_change). Highbay assembles before it saves
the last slice as checked, so when assembling fails, for example because
of a Git error, that slice stays `active` and its Builder's next
`check_project` retries the assembly.

<a id="studio-repair"></a>

**Repairs after a failed verification.** When a verification of the
assembled commit fails, the next `get_builder_assignment` reopens slices for
repair, judging only from the Builder view of the report (hidden scenarios
appear as `holdout-N`). A Story scenario's failure reopens the services of
its flow and the services they depend on through the C4 model and Pulse; a
failure whose checks name only `services/<svc>/` paths reopens those
services; and any failure that cannot be attributed, a scenario that did
not run or a harness error, or a failure of hidden scenarios only reopens
every slice. A reopened slice becomes `active` again at the current base
(`queued` when its Builder already holds another), keeps its branch's
commits, and is marked unread so its Builder is told to repair it; the
Builder reads the failure with [`get_verification`](#get_verification). The
assembled commit is cleared until every slice is checked again.

**The build working copies.** Highbay creates linked Git working copies
inside the project folder: `.highbay-build` (one Builder) or
`.highbay-build-1` to `.highbay-build-4` (parallel Builders), each on its
current slice's branch, and, when no verification settings are stored,
`.highbay-tests` on `highbay/tests-<n>` for the Tester, starting at the base
commit `g0`. It adds `# Highbay's working copies.` and the copies' folders,
such as `.highbay-build/` and `.highbay-tests/`, to the repository's own
`.git/info/exclude` file, never to a tracked file, so `git status` stays
clean. Starting a build creates any missing working copy and leaves existing
copies where they are; when each worker first reads its assignment for a new
numbered build, Highbay switches its copy to its branch (first committing any
uncommitted files left on an earlier build branch of that role onto that
earlier branch with `Left uncommitted when change <id> started`). Accepted
tests are commits on `highbay/tests-<n>`, so deleting a working copy loses
only uncommitted work: the next build recreates the folder.

A project has one open build, numbered `n`, whose `taking.state` is `building`,
`passed`, `merged` or `dropped`. Building another change is refused with
`previous_change_open` until the open build is `merged` or `dropped`. Building
the open build's own change again before it is `merged` or `dropped` keeps its
starting commit (requiring `replaces` while `taking.state` is `building`). It
gets a new number, with a new base commit and new slice and tests branches,
so its slices start over and earlier slice commits stay on the old
branches. Building it again after a merge
starts a new numbered build from the project's current `HEAD` commit, and so
does a build after a drop once the revision to build was drafted after that
drop; a revision drafted before it is refused with `drafted_before_drop`. A
proposed revision is built only after the user adopts it.

**Required tests.** For a build with a Tester, Highbay writes the test
module's Story table, `eval/design/story_tests.go`, which declares one scenario
per finished flow of the saved Story, and generates `eval/gen/` against the
base commit `g0`, including `eval/gen/topology/cluster_gen.go` and the
evaluator program `eval/gen/cmd/<system>-evals/main.go` (see
[the system's test module](#system-test-module)). For example, a finished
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
says what failed (the preparation's time limit or a server stop, a download
of the module's dependencies that fails outside the Tester's changes, the
generator and its phase, or writing the generated folder into the copy; for
any other cause, the reason points at the server's trace) and the user's
step, which ends with building the change again. In a build that is the
Tester's only, Highbay verifies the base commit `g0` itself once it accepts
the tests.

**Limits and recovery.** A build start's saving and copy-making, and the
writing of the required tests on the Tester's read that marks its
assignment read, each have five minutes and continue if the page closes. One
operation at a time uses each working copy. A build start does not wait: it
answers `working_copy_busy` while another start, a worker's assignment read,
one of the Builder's tools (`generate_code`, `check_project`,
`update_dependencies`, `verify_change`) or a check of a report is running. A
worker's assignment read and the Builder's tools are refused too while their
copy is in use (`working_copy_busy`, or `conflict` for `verify_change`); only
Highbay's check of a report waits for the copy. After a start has saved the
build and made the copies, bringing the team up has 45 seconds. A team
problem after saving leaves the build and its roles in place. Follow the
recovery step, then choose **Start the agents**. If the server stops after
saving, the saved build stays; building again makes any missing working copy
and registers the roles. Required tests that a stopped read did not finish
writing are written again at the Tester's next report. A base commit
advance that a server stop interrupted is finished when the server starts.

### `start_build`

`POST /changes/{change_id}/build`. **Input:** `change_id`, `request_revision`
(the agreed revision), `replaces?` (`ReplacedBuild`: `change_id`,
`started_at`), `choices?` (see [worker choices](#start_team_agents)). Only
`builder` and `test_writer` are valid keys in `choices`. **Output:**
`StartBuildResult` (`build`, `team`).

- `build` is the saved `StartedBuild`, as `get_build` returns it.
- `team.state` is `ready` with the team result or `unavailable` with a
  recovery `step`.
  A team warning still means the build was saved. `ready` means the worker
  start request completed. Inspect the observed role states to see which
  agents are running. The page displays the outcome with its time.

Every refusal below saves no build and registers no role.

| Refusal | HTTP | Recovery |
| --- | --- | --- |
| `not_found` | 404 | No card has this `change_id`. |
| `conflict` | 409 | The card is not confirmed, `request_revision` is not its agreed revision, the agreed revision records no design, or `replaces` was supplied when no open build exists or after the open build changed. |
| `previous_change_open` | 409 | Another change's open build (`OpenBuildRefusal`: `name`, `message`, `change_id` and `build`, the open build as `get_build` reports it, with its `started_at` and `taking`) is still `building` or `passed`; merge or drop it first. |
| `unfinished_build_open` | 409 | This change's open build (`OpenBuildRefusal`) is still `building`, and `replaces` was omitted or did not match its `change_id` and `started_at`. |
| `drafted_before_drop` | 409 | The agreed revision was made from a draft before a build was dropped; the Architect refreshes the Story and revises the change, and the user adopts the revision before building. |
| `design_changed_outside` | 409 | A design file at the build's starting commit is not a version the agreed revision was made from: it was changed outside Highbay. The message names the file and the commit. |
| `unprocessable` | 422 | Two finished flows would have the same test name, or one has an empty name; the Architect revises the Story. For a system: nothing to build changed from the starting commit (`No service contracts, specifications, flows, or examples changed from the base commit; revise the Change Card before starting a build.`), or only flows or examples changed while the project uses stored verification settings (`Only Flows or Examples changed and this project uses operator-stored verification tests, so no worker has changes to build.`). |
| `not_repository` | 409 | Make the project folder a Git repository and commit its files. |
| `no_commit` | 409 | Commit the project's files. |
| `no_test_layout` | 409 | The project has neither stored verification settings nor the test layout; store verification settings, then build again. |
| `git_identity_missing` | 409 | Configure Git's name and address, then build again. |
| `copy_folder_in_use` | 409 | Move the project's `.highbay-build`, `.highbay-build-<k>` or `.highbay-tests` entry, which is not Highbay's working copy, out of the project. |
| `tests_branch_in_use` | 409 | Another working copy holds one of the build's branches; the message names it and the step. |
| `working_copy_busy` | 409 | Build again when the current build start, assignment read or report check has ended. |
| `unavailable` | 503 | The server is stopping or the start ran out of time; build again. |

### `set_build_queue`

`PUT /builds/queue`. **Input:** `change_ids` (the whole queue, first to build
first). **Output:** `ChangeList`.

Highbay builds one change at a time. When no open build holds the queue and
the queue is not paused, it starts the first queued change without a
`last_error` at its pinned agreed revision, exactly as `start_build` would,
and the change leaves the queue. The queue runs on the server: it tries when
the server starts, after a confirmation, a reorder, a resume, a merge or a
drop, and again shortly after a start found the working copies busy. A build
merged with Git outside Highbay is noticed at the next of these.

Each listed change must be the user's confirmed change; it is pinned to its
agreed revision. A queued change left out leaves the queue and stays agreed,
which is how the Studio's `Agreed · not queued` group holds it. Reordering clears every
listed change's `last_error`, so the queue tries each again.

When the queue's start of a change is refused for a reason the user must
resolve, such as `drafted_before_drop`, `design_changed_outside` or
`git_identity_missing`, the refusal's message becomes that change's
`last_error` and the queue moves on to the next change. An open build is not an
error: the queue waits for the user to merge or drop it, even when it is a
build of a queued change, whose passed result may still be merged. Busy
working copies, a stopping server and faults are not the change's fault
either: the queue tries again later, waiting longer after each such pass, up
to five minutes, while the server runs. Pausing, removing or reordering while
the queue is starting a change always wins: that start saves nothing.

Only the project owner, whose team builds the queue, may change it or see it;
any other caller reads an empty queue.

| Refusal | When |
| --- | --- |
| `forbidden` (`403`) | The caller is not the project owner. |
| `not_found` (`404`) | No card has one of the `change_ids`. |
| `conflict` (`409`) | One of the changes is not confirmed. |
| `unprocessable` (`422`) | A `change_id` appears more than once. |

### `set_build_paused`

`PUT /builds/paused`. **Input:** `paused`. **Output:** `ChangeList`.

While paused, the queue starts nothing automatically. The open build and its
agents keep working unless dropped with [`drop_build`](#drop_build).
Resuming lets the queue start its next change at once when no open build holds
it. A caller other than the project owner is refused with `forbidden` (`403`).

### `drop_build`

`POST /changes/{change_id}/build/drop`. **Input:** `change_id`, `started_at`
(RFC3339). **Output:** `ChangeBuild` (`change_id`, `drafted_before_drop`,
`build` with `taking.state == "dropped"` and `kept_branches`).

The user's **Stop the build** confirmation in the Studio's **Changes** drawer.
Marks the open build
`dropped` when its `change_id` and `started_at` match (the page offers the
action while `taking.state` is `building` or `passed`; a `merged` build may be
dropped too), records the build's branches that already hold commits beyond
its starting commit in `kept_branches` (`highbay/build-<n>`,
`highbay/tests-<n>`, and for a system every `highbay/base-<n>-g<k>` and
`highbay/build-<n>-<service_key>` branch), stops that build's workers, refuses their tools with
`no_build`, and causes the next [`refresh_story`](#refresh_story) to remake
`.highbay-draft` from the project folder. The dropped build no longer blocks starting another build,
but an agreement drafted before the drop still cannot be built. The Architect
refreshes the draft and revises the change, then the user adopts that revision;
[`get_build`](#get_build) reports this condition as `drafted_before_drop`. Other
start checks still apply.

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

1. It writes the required tests into the copy again from the Story. Like the
   Tester's read that marks its assignment read, it first removes any
   `.highbay-gen-*` staging folder that a
   write cut short by a server's death left in the test module. An entry with
   such a name that is a link, a file, or a folder holding anything but a
   generated `gen` folder is the Tester's and is left alone.
2. It checks that `.highbay-tests` is on `highbay/tests-<n>` with no Git operation
   in progress and that only files inside the test module changed since the
   commit the tests branch started from (`g0` for a system), regenerates the
   generated folder in a private snapshot, downloads the module's
   dependencies, builds the test program `./gen/cmd/<system>-evals` (10
   minutes), and lists its
   scenarios (60 seconds). The build and the listing run as ordinary
   processes with your file and network access, each in its own process
   group that the check stops; a process that starts its own session leaves
   its group and keeps running. The whole judgment has 15 minutes. Before
   recording an acceptance, it also checks that the tip of `highbay/tests-<n>`
   descends from that commit without commits from other builds' branches.
   For a system, generation stages the base commit's design and generated
   contracts beside `eval/`, a committed `go.work` is refused, and the test
   program compiles against the base commit's design and generated code
   only, without any service's implementation, so the tests cannot import
   one.
3. Its verdict replaces `reported` and marks the Tester's assignment
   unread:
   - `needs_changes`, with findings, such as a missing hook method, a file
     changed outside the test module, a scenario tagged `holdout`, a module
     that does not declare exactly one evaluation suite, or a build or
     listing that ran out of time (when building hits the 10-minute limit, the
     finding says `The test program did not finish building within 10 minutes. Report again: the retained build cache can reuse compilation that completed. If it still does not finish, make the test module build faster, for example with fewer or smaller dependencies.`);
   - `accepted`: Highbay commits the tests on `highbay/tests-<n>` and marks the
     Builder's assignment unread too;
   - `could_not_run`: a cause the Tester cannot fix, with the user's
     step.

Highbay never shows the output of the dependency download, which may hold
proxy settings, so it decides whose failure a failed download is from what it
can compare. When the test module's `go.mod` and `go.sum` are those of the
copy's base, or the base's own cannot be downloaded either, the check could
not run, and the step has the user run the download in the terminal `highbay`
was started from, where its output can be read. When the base's lists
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
it, and the next server judges every reported build when it starts. A
verdict that could not be saved is judged again a minute later, and when a
build could not be read at all, at a start or before a judgment, the checker
reads the builds again a minute later. Each is tried up to three times in a
row; after that the build stays `reported` until the next report or server
start. Findings contain no absolute path.

### `get_build`

`GET /changes/{change_id}/build`. **Output:** `ChangeBuild` (`change_id`,
`drafted_before_drop`, `build`).

This read can check Git to determine whether the build has been merged.
The supervisor owns worker cleanup after a merge or drop.

`drafted_before_drop` reports one precise admission condition for the current
agreed revision: its saved record of how the design was drafted predates the
current actual drop, so `start_build` would refuse it with that error. It stays true while a
proposal waits, including a refreshed proposal, and becomes false once the
user adopts a revision drafted after the drop, even if `request_revision`
stays the same. To recover, the Architect calls `refresh_story` and `revise_change`
from that refresh, then the user adopts the revision. It is false without an
agreed revision or saved record of its draft. False does not guarantee the
other start checks will pass; `start_build` rechecks concurrent changes. `drop_build`
returns the same required fact in its `ChangeBuild` result.

`build.state` is `not_started` when `change_id` is not the project's open build
(or its builder-only build lost stored verification settings), otherwise
`started` with:

| Field | Meaning |
| --- | --- |
| `request_revision`, `started_at` | The revision built and when. |
| `in_force` | `true` while that revision is the agreed one, including while a proposed revision waits; `false` when adoption or confirmation changes the agreed `request_revision`. Adopting a refreshed draft with unchanged content can keep it `true`. The build is not redone by itself. |
| `taking` | How the open build stands with the project folder's branch: `building`, `passed` (with `run_id`, `candidate_commit`, `candidate_branch` `highbay/build-<n>`, `tests`—`evaluator` or `written_tests` with `commit` and `branch` `highbay/tests-<n>`—and `base_in_branch`), `merged`, or `dropped` (with `kept_branches`). |
| `required_test_count` | Finished flows in the saved Story; `0` means no test was required. It counts entries; it does not judge what the tests assert. |
| `required_tests` | Required for every caller: one `RequiredTest` per finished flow in the saved build Story, in declaration order (`story`, `flow_key`, `scenario`, `hook`, and `example_ids`, the flow's example IDs, when it declares any); empty when none. Later agreement edits do not replace this list. It names requirements, not a mapping from findings to tests or proof of evaluator coverage. |
| `base_generation`, `slices` | For a system's build: the current base commit's generation `k` (`highbay/base-<n>-g<k>`), and one entry per affected service (absent for a build that is the Tester's only), described below. |
| `builder` | `read` (whether the Builder read its assignment), plus optional `branch` (`highbay/build-<n>`), `head_commit` (in `get_build` while `taking` is `building`: the commit `highbay/build-<n>` points at once it differs from the starting commit, which for a system is the assembled commit; omitted in other states—a passed build records its verified `candidate_commit` in `taking`), `last_check_passed` and `last_check_at` (outcome and completion time of the latest completed `check_project` for this build on the Builder's working folder, committed or not; independent of `head_commit`). |
| `test_writer` | `read`, `report` (0 until the first report, one more with each) and `tests`. |

Each entry of `slices` (`BuilderSliceProgressItem`) has:

| Field | Meaning |
| --- | --- |
| `service_key` | The service under `services/<service_key>/`. |
| `state` | `active` (a Builder owns it), `queued` (it waits for a Builder), `needs_changes` (its last check failed; `findings` says why) or `checked` (its committed branch passed `check_project`). |
| `worker_handle`, `branch` | The Builder that owns or finished it, and its branch `highbay/build-<n>-<service_key>`. |
| `base_generation` | The base commit generation the slice is on. |
| `slice_commit` | The checked commit, when `checked`. |
| `last_check_passed`, `last_check_at`, `finding_count` | The latest `check_project` of the slice and the number of open findings. |

`required_tests` also appears in other responses carrying `StartedBuild`,
including build start and drop. Regenerate validating clients for this required
field and update the server and embedded page together. Existing saved builds
need no conversion; the server derives the list from their saved Story.

`taking.state` becomes `merged` when the project folder's checked-out branch
holds the commits of one passed run: the Builder's commit and, for written
tests, the tests commit. Stored evaluator tests are never merged. Each commit
counts when it is in the branch's history or a squash commit holds every file
it changed as that commit has it. A merged build no longer blocks starting
another build; `start_build` still applies its other checks.

`tests.state` is `not_used` (stored verification settings), `assigned`,
`reported`, `needs_changes` (`finding_count`, never the text), `accepted`
(`commit`, `not_judged`) or `could_not_run` (`reason`, `step`); each verdict
carries `checked_at`. A build started with only the Builder is usable while
verification settings are stored; once they are removed, it reads as
`not_started` and the user builds again.

### `get_test_findings`

`GET /changes/{change_id}/build/findings`. **Output:** `TestFindings`
(`change_id`, `request_revision`, `started_at`, `report`, `checked_at`,
`findings`).

The text of Highbay's findings while the tests are `needs_changes`, for the
Studio, with the build and the report they belong to (`report` is 0 when
the problems were found while writing the required tests, before any report).
`conflict` (`409`) in any other state, naming it; `not_found` when there is no
usable build.

### `list_builder_assignments` and `get_builder_assignment`

`GET /assignments/builder`, `GET /assignment-updates/builder?since_version=<version>`
(`wait_for_builder_assignment`) and `GET /assignments/builder/{change_id}`.
**Output:** `BuilderAssignmentList` (the open build's assignment while that
build is open, not dropped, and needs the Builder—until a verification of it
passes with current inputs; empty otherwise), `BuilderAssignmentWait`
(`assignments` and an opaque `version` naming that list, returning immediately when
`since_version` is omitted or differs, or after up to 30 seconds of server-side
waiting so workers without Chorus never busy-poll; traced without saving to
`traces.jsonl`), or one `BuilderAssignment`
(`change_id`, `request_revision`, `in_force`, `working_folder`, `read`,
`written_tests`, and on a slice `service_key`, `slice_branch`,
`base_generation`, `assembled_commit` and `findings`).

The Builder works in `working_folder`, inside its working copy (never in the
project folder), and runs every Go command with `GOWORK=off`. `written_tests.state` is `not_used`,
`not_yet_accepted`, or `accepted` with the tests commit and the verdict's time.
Reading one assignment marks it read; listing changes nothing.

On a system's build, each Builder has its own working copy, and its
assignment is its current slice:

| Field | Meaning |
| --- | --- |
| `service_key` | The service the Builder implements. It changes only hand-written files under `services/<service_key>/`, never its `design/`, its `cmd/<service_key>/main.go` or any `*_gen.go` file. |
| `slice_branch` | `highbay/build-<n>-<service_key>`, the branch checked out in `working_folder`. |
| `base_generation` | The base commit generation `k` the slice is on (`highbay/base-<n>-g<k>`). |
| `assembled_commit` | Once every slice is checked: the assembled commit on `highbay/build-<n>`. The first Builder passes it to [`verify_change`](#verify_change). |
| `findings` | The slice's open findings, such as the latest failed check. |

`get_builder_assignment` switches the working copy to the slice's branch,
creating it at the current base commit when it does not exist yet, and moves
a clean copy onto the latest base commit when the base advanced. After a
failed verification it first reopens slices for [repair](#studio-repair).
With every slice of its slot checked, it shows the latest checked slice and
moves nothing.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | There is no usable open build of that change; on a system's build, no slice is assigned to this Builder (`no slice is assigned to this Builder worker`), or the build is the Tester's only (`this Studio build updates Flows or Examples only and has no Builder slice assignment`). |
| `forbidden` (`403`) | The caller is not a Builder registered for the open build. |
| `no_build` (`409`) | The open build was dropped. |
| `copy_off_branch` (`409`) | The working copy has a Git operation in progress, holds uncommitted files Highbay will not move, or could not be rebased onto a new base commit without conflict; the message names the step, such as committing the service's changes or running `git rebase`. |
| `working_copy_busy` (`409`) | Another operation is using the working copy, its files changed while Highbay moved it, or a new build started. |
| `working_folder_missing` (`409`) | The working folder is missing or not a directory. |

### `list_test_writer_assignments` and `get_test_writer_assignment`

`GET /assignments/test-writer`, `GET /assignment-updates/test-writer?since_version=<version>`
(`wait_for_test_writer_assignment`) and `GET /assignments/test-writer/{change_id}`.
**Output:** the list (the open build's assignment while that build is open, not
dropped, uses a Tester, and its tests are not yet `accepted`; empty
otherwise), `TestWriterAssignmentWait` (`assignments` and an opaque `version` naming that list,
waiting up to 30 seconds when `since_version` matches and omitted from
`traces.jsonl`; after `report_tests_finished`, inspect both the first call
without `since_version` and subsequent waits, and as soon as the assignment is
absent or `progress.tests` is no longer `reported`—including when a fast check
finished before the first wait—call `get_test_writer_assignment` for the
verdict or `no_build` refusal), or one `TestWriterAssignment`:

| Field | Meaning |
| --- | --- |
| `request_revision`, `in_force`, `progress` | As in `get_build`. |
| `working_folder` | The project's folder inside the Tester's `.highbay-tests` working copy on `highbay/tests-<n>`. |
| `design_source`, `stories` | The design and Story as agreed at the built revision; later revisions do not change them. |
| `answers` | Each question of the agreed revision with the option the user confirmed (`id`, `question`, `answer`), in question order; empty when the revision asked none. |
| `examples`, `preserved_behaviors` | The revision's confirmation examples and preserved behaviors, exactly as the user confirmed them. |
| `required_tests` | One entry per finished flow: `story`, `flow_key`, `scenario`, `hook`, and `example_ids` when the flow declares examples. |
| `findings` | The text of Highbay's findings while `progress` is `needs_changes`; empty otherwise. The list carries only their number. |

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
as it is: Highbay writes it from the agreed Story and generates `eval/gen/` when
`get_test_writer_assignment` marks an assigned build's assignment read, and
again at each report. After changing the test module's design, the Tester
reports, and Highbay generates the module again; it can also run `highbay gen
-dir eval` in `working_folder` first, which writes the same files (see [the
system's test module](#system-test-module)).
Reading an assignment marks
it read. `get_test_writer_assignment` refuses with `not_found` (`404`) when
there is no usable test assignment for this change, and with `no_build` (`409`,
when the open build was dropped), `copy_off_branch` (`409`),
`working_copy_busy` (`409`) or `working_folder_missing` (`409`).

### `report_tests_finished`

`POST /assignments/test-writer/{change_id}/finished`. **Input:** `change_id`,
`request_revision`, `coverage_statements` (required array; `[]` means **Not
stated**). **Output:** `TestWriterAssignmentItem`.

Each statement has `scenario` (the exact declared test name), `question_ids`
(from the assignment's `answers[].id`), `example_ids` (from the assignment's
card-level `examples[].id` or, on a system's build, flow-owned example IDs
declared on that statement's own Story scenario in `required_tests[].example_ids`),
and `explanation` (what the writer says its interaction or assertion exercises).
Both ID arrays are required, and at least one must name a requirement. One
scenario has one statement; a requirement may be named by several scenarios.
The server rejects duplicate or foreign requirement references before saving
a report. It checks scenario names against the test program it already lists,
including extra declared tests, without a second compilation or listing.
An unknown scenario produces a finding to correct the report statement.

Statements are the Tester's account; Highbay does not judge them. Missing
statements on older saved reports read as **Not stated**. The assignment keeps
the latest submitted statements for correction after findings or a check that
could not run. Build shows the accepted report's statements with the built
answers and examples. Approve keeps that same evidence for its selected run,
independent of later revisions, builds or reports; old runs and configured
evaluators without this evidence say **Not stated**. Existing test acceptance
and approval requirements remain in force.

Records `reported` from any state, raises `report` by one, clears an earlier
verdict, returns at once and wakes the report checker.

| Refusal | When |
| --- | --- |
| `invalid_coverage` (`400`) | A statement repeats a scenario or reference, names no requirement, or refers to a question/example outside the built agreement. Nothing is saved. |
| `no_build` (`409`) | The open build was dropped. |
| `assignment_unread` (`409`) | The Tester has not read the open build's assignment; call `get_test_writer_assignment` first. |
| `copy_off_branch` (`409`) | `.highbay-tests` is not on `highbay/tests-<n>` or has a Git operation in progress. |
| `working_folder_missing` (`409`) | The Tester's working folder in `.highbay-tests` is missing or not a directory. |
| `conflict` (`409`) | Another revision than the assignment's, or the project stores verification settings and uses no Tester. |
| `not_found` (`404`) | No usable test assignment for this change. |

---

## Team supervision

The project server tracks each registered role's assignments, Herdr Core
terminal status, and Chorus connection. The browser sends messages through
Chorus and opens live terminals through the project server. An external coding
session may attach as the Architect (`guide`) and take terminal input in its
own client.

Chorus-connected sessions keep `chorus watch <handle> -wait 24h </dev/null`
armed across turns. Claude Code runs the watch in the background and can finish
its turn. Codex can wait inside an open turn using `write_stdin`, so Herdr Core
can still report `working` after the agent finishes its assignment.

Highbay shows the Skeptic, each Builder, and the Tester as **Idle** (`waiting`)
even if their terminals report `working` when the latest assignment read
succeeds and finds no work for that role and handle and the connected Chorus server
shows the same handle holding a watch. The Architect's chip follows its terminal
when one is present. An agent can still show **Idle** after receiving an
assignment or **Working** after finishing one until Highbay reads assignments
again. It reads assignments after terminal or swarm changes and every 30 seconds
otherwise. The Chorus watch view updates separately through a 60-second long
poll.

Managed terminals receive waiting instructions when started. Attached sessions
read them from the installed `/highbay` skill. After upgrading Highbay, run
`highbay setup -global` and restart running agent terminals or re-invoke
`/highbay` in an attached session to pick up updated instructions.

The roles are `guide` (the Architect), `skeptic`, `builder` and
`test_writer` (the Tester). A system's build with parallel slices registers
one `builder` role per Builder, each with the `service_key` of its current
slice. The Studio's **Choose agent / model…** offers installed agent, model,
and permission choices. The project saves choices by role and uses them when
it starts a missing agent. A project with configured tests needs no Tester.
When no choice is saved, Highbay prefers, for the Skeptic, an agent family
other than the Architect's and, for the Tester, one other than the Builder's,
and reuses the only family installed otherwise.

### `get_team`

`GET /team` reads `team`, `channel`, `chorus_status`, `roles`, `saved_choices`,
and `dismissed_notices`. `chorus_status` is `connected` or `unavailable`.
Roles appear in `guide`, `skeptic`, `builder`, `test_writer` order, Builders sorted
by working folder. This read starts no processes and marks no assignments
read.

| Role field | Values |
| --- | --- |
| `role` | `guide`, `skeptic`, `builder`, or `test_writer`. |
| `service_key` | For a Builder bound to one service's slice, that service. |
| `handle` | The role's Chorus handle. |
| `has_terminal` | Whether the browser can open the role's Herdr Core terminal. |
| `terminal_managed` | Whether Highbay started and manages `has_terminal` interactively (`false` when observed passively or when `has_terminal` is `false`). |
| `state` | `not_started`, `ended`, `starting`, `needs_you`, `working`, `waiting`, `error`, or `unknown`. |
| `attention` | `none`, `permission`, `question`, `auth`, `silent`, or `unknown`. |
| `assignment` | `unread` when the role owes a read, `nothing_owed` when a working role owes none, `no_work` when the build needs nothing from the role, or `unknown`. The Architect reads `no_work`. |
| `choice` | The role's saved agent choice, when set. |
| `active_change_id` | The Change Card the active role is currently working on, when Highbay knows it. |
| `activity` | Plain-English description of the active role's latest observed step while working. |

### `get_team_conversation`

`GET /team/conversation` reads the project's Chorus team, channel,
connection status, chronological channel and user direct messages, and
its optional pin. Every message includes its sender, sender role, target,
sequence within the target, text, and timestamp in Unix milliseconds.
A reply includes `reply_to`, the original message's sequence in the same
target. New messages advance `wait_for_changes`.

### `send_team_message`

`POST /team/messages` posts the user's `text` (0–3,500 characters) and optional
`attachments` (1–5 files, each with `name`, `media_type`, and 1 B–5 MiB base64
`data`); at least non-blank `text` or one attachment is required (`422` when
both are empty). `to` accepts `team`, `guide` (the default), `skeptic`,
`builder`, or `test_writer`; with several Builders, `to: "builder"` also
needs `service_key` to choose one. Role targets become mentions in the
project channel; a message to the Skeptic starts it when it is missing. Supply `reply_to` to reply
to a message in that channel. Highbay writes uploaded attachments as `0600`
files in `attachments-<project_id>/` (removing them if posting to Chorus fails)
and appends a structured attachment list naming each saved file path so coding
agents read attached files from disk without copying file contents into Chorus
channel history.

The first message to the Architect or the team starts an Architect when there is no active
one. Supply `guide_choice` to select its client, or let Highbay use the
saved choice or discover an installed default. One optional `context`
lets the browser request a separate new Change Card (`new_change` with
`scope: "separate_card"`), ask the Architect for a free-form revision of an
existing Change Card (`refine_change`), include answers to revise
(`revise_answers`), or attach the selected architecture element
(`architecture_element`) or Story flow (`story_flow`), or point the
Architect at one element of the Studio (`studio_key`). `new_change`,
`refine_change`, `revise_answers` and `studio_key` require `to: "guide"`
(`Send change authoring messages to the Architect.`), while
`architecture_element` and `story_flow` are valid for `guide`, `skeptic`, `builder`,
`test_writer`, or `team`. A successful request returns the posted message.
An invalid selection or context returns `422`, such as `service_key targets
only a builder worker` or `multiple service-scoped builders are registered;
specify service_key to message one`.

A `studio_key` context carries `target_kind` (`flow`, `step`, `area`,
`container`, `relationship`, `decision`, `skeptic_finding` or `doc_symbol`),
`target_key`, an optional `gesture` (`add_step`, `rename`, `delete`,
`move_to_area`, `move_to_service`, `split_area_to_service` or
`ask_architect`), and the `change_id` and `request_revision` the user was
looking at. Highbay adds the target to the message the Architect reads and
checks neither the card nor the revision; the Architect makes the change in
its draft. The Studio's step and contract-sheet requests send it, and
[`answer_decision`](#answer_decision) sends one for a Decision.
When Chorus or Herdr Core cannot accept the request, it returns `503`.

A `revise_answers` context carries `change_id`, the `request_revision` of the
change's latest revision, and `answers`: a map of question `id` to the user's
answer, which is one of the question's `options` or the user's own text.
Surrounding spaces are dropped, and text that then equals an option is that
option.
Highbay checks the answers against that revision, posts the message, and then
records the answers, each replacing the answer recorded earlier for its
question, and
[`get_change`](#get_change) reports them as `draft_answers` and
`pending_answers`. On an agreed revision, an answer equal to the confirmed one
is recorded only when it replaces a recorded answer, which takes back an
earlier request to change it. The message
the Architect reads lists each question's text with its answer. A message that
cannot be posted records nothing, so no answer is ever reported as waiting for
an Architect who did not receive it. Highbay handles one such message at a time.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | `revise_answers` names a `change_id` with no card. |
| `conflict` (`409`) | `revise_answers` names a `request_revision` that is not the change's latest revision, or another revision became the latest while the message was being posted; the message was then sent and no answer was recorded. |
| `unprocessable` (`422`) | `revise_answers` carries no answer, or answers a question the revision does not ask. |

<a id="show_team_pane"></a>
### Terminal stream

`POST /team/roles/{role}/terminal-ticket` issues a single-use ticket for
the role's terminal (`guide`, `skeptic`, `builder` or `test_writer`, with
`service_key` to choose one of several Builders), valid for up to 30 seconds. Use the ticket in the
query when upgrading `GET /team/roles/{role}/terminal` to a WebSocket.
Optional `cols` and `rows` set the initial size. Use `observe=true` for a
server-enforced read-only attachment that ignores client input, resize,
and focus frames and processes only flow-control credit frames.

The browser sends input bytes, resizes, focus events, and credit. The
stream returns output bytes, resizes, and the reason when it closes.
Replenishing credit after rendering returns rendered bytes to the
256 KiB output window. Missing terminals return `409` and invalid,
expired, or reused tickets return `422`.

### Role controls

`POST /team/roles/{role}/restart` (`restart_team_role`) stops and removes the
existing Highbay-managed terminal for `role` (`guide`, `skeptic`, `builder`,
or `test_writer`, with `service_key` to choose one of several Builders), if
any, and starts a fresh managed terminal using the optional
`choice` payload, the role's saved choice, or an installed default. External
user-attached sessions are never replaced. It returns `204` on success, `409`
(`role_not_running`) when the role runs in a session Highbay did not start or
is a worker no build has registered, `422` (`unprocessable`) when the selected
coding-agent client is not installed or does not support the requested options,
or `503` (`team_unavailable`) when Herdr Core or Chorus cannot perform the
restart.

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

### `list_team_agent_options`

`GET /team/agent-options` reports installed executables and supported launch
options for Claude Code, Codex, Antigravity, Cursor, and OpenCode.
`build_roles` is `["builder"]` when verification settings name the tests,
or `["builder", "test_writer"]` otherwise.

Each entry in `agents` includes `client`, `program`, `title`,
`model_supported`, `thinking_supported`, `yolo_supported`, and optional
`yolo_effect`. Each model in `models` includes an `id`, `display_name`, and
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

### `dismiss_team_notice`

`POST /team/notices/dismiss` saves a project dismissal. Send `notice`
with `single_agent_family`. A successful request returns `204`.

### `ensure_team` (management)

`POST /project/team` returns existing `team`, `roles`, and `step` to the
server's management client. The call only reads project team metadata.

### `attach_guide`

`POST /project/attach-guide` registers an existing coding session as the
Architect. Send its `client`, `hc_terminal_id`, and `ancestor_pids` when the
client provides them from a direct Herdr Core session. Highbay matches a
live local terminal to the project and registers `has_terminal: true`
when it can label that terminal. The result also includes `team` and the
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

---

## Views page

The server serves Highbay Studio at `GET /views` on its loopback address.
`highbay` opens a single-use link in the address fragment
(`/views#link=<link>`). The page removes the fragment after exchanging
the link. Browser storage keeps the session credential in `localStorage` for
that origin (with zero cookies) and restores sign-in after a reload or when
opening another tab on the same project server. In-place
[updates](#highbay-update) carry the session forward. After a separate stop and
start, run `highbay` or ask the Architect to [reopen Highbay](#open_views) to
get a new link.

Opening a fresh link in the same tab reloads the page through the normal link
exchange. If the page holds words the user wrote and has not sent, such as a
Decision answer, a requested step change, a new change request, a reason to
dismiss a review note, a prompt draft for the Builder, a question about a
service, the first goal, or composer text, the page removes the link from the
address, holds it only in memory and shows `#highbay-pending-link`: "Send or
discard them first." **Discard edits** appears while such words remain, and
**Open link** stays disabled until none do. The link still expires two minutes
after it was printed, not after it was pasted. A used or failed link is
reported as such (`This link was already used`, `Highbay could not open this
page`). When the server answers `401`, as it does after a restart, the page
shows `#highbay-session-ended` ("This page’s Highbay session has ended."),
keeps the unsent words visible and copyable, and explains how to reopen the
workspace. Leaving the page with unsent words asks the browser to confirm.

The Studio shows no Chorus handles, channel names or terminal dimensions. Its
parts, top to bottom and left to right:

| Part | What it is |
| --- | --- |
| **Studio bar** | One 48-pixel row: a breadcrumb of the system's name, the change switcher (the open change's short title, then, for a change compared with an earlier design, how many changes it makes, such as `· 7 changes`) and the subject badge; the view tabs and **Split**; the status, the primary action and `⋯`. |
| **Stage** | The selected view of the subject: **Flows**, **System (C4)** or **Design Doc**, or **Flows** and **System (C4)** side by side with **Split**. Notices about the subject sit above it. |
| **Team rail** | The conversation with the Architect and the team, above the list of agents, with a line at the bottom that says, for a change, where the Skeptic's review of the revision on screen stands: `Review in progress`; `Review finished · <n> review note(s) need(s) your decision →`, counting the snapshot's `review_note` blockers no open Decision addresses, which the panel lists as rows, a button that opens the first of them on **Flows**; else `Review finished · <n> review note(s) is/are on open decision(s) →`, counting the `review_note` blockers an open Decision addresses, whose rows carry a `Review note` mark, a button that opens the first such Decision; else, on a proposal, `Review finished · nothing needs your decision` (with ` · <n> notes` when the Skeptic found any), and on an agreed change no line; `Review skipped: you agreed without it`; or `No review ran for this revision`. A button on its left edge (`Hide the team panel`, `Show the team panel`) collapses it to a strip of the agents' initials and opens it again; the strip opens it too. Hidden on narrow screens, and while the conversation is maximized. |
| **Drawers and sheets** | **Changes** (the open change's details, the changes and the build queue), **Verification evidence**, **Try it live**, and the terminal drawer. |

A *subject* is what the Studio shows: the design in the repository's current
commit, a Change Card's agreed revision, or its proposed revision. The page
reads each subject with [`get_studio_snapshot`](#get_studio_snapshot). The
subject badge names it: `Design read from repository · Not yet checked`,
`Proposal`, `Proposed revision`, `Building`, `Checked`, or `Checked · <commit>`.

### First goal

A project with no Change Card whose repository design has no flows and no
services opens to **What should this system do?** The
user writes the goal and chooses **Start designing**, which sends it to the
Architect with [`send_team_message`](#send_team_message) (starting the
Architect when none runs). The page then shows the project's progress from
`initializing_phase` and `draft_state` ([`list_changes`](#list_changes)), such
as `Setting up the project`, `Drafting the design` or `Checking the design`,
and lists what a failed design check found under `What the design check
found`.

### Studio bar

| Control | What it does |
| --- | --- |
| The open change's short title (**Changes** when none is open) | Opens the **Changes** drawer, which starts with the open change's details (see [Changes and builds](#studio-changes-and-builds)). For a change compared with an earlier design that changes something, the count of its changes follows the title (`· <n> change(s)`), and the button's name and tooltip end with `(<n> change(s) to the design)`; the title gives way first on a narrow bar. On a phone the bar leaves the count out, and the details' `What it changes` says it. |
| **Flows**, **System (C4)**, **Design Doc** | Selects the view. Hidden on the first-goal screen. |
| **Split** | Shows **Flows** and **System (C4)** together. Hidden on narrow screens. |
| Status | Where the subject stands, such as `Not evaluated yet`, `Skeptic reviewing…`, `✓ Ready`, `Queued · #2`, `Builds paused · #2 in queue`, `Build dropped`, `✓ Verified`, `✓ Approved · not merged yet` or `✓ Merged`; while the Architect has not yet made a change asked on a step, `Waiting for the Architect (<n> step(s))` replaces `✓ Ready`, `Skeptic reviewing…`, `✓ Verified` and `✓ Approved · not merged yet`. While Decisions remain open, it is the button `N decisions left →` (`N review notes to decide →` when only review notes wait, `N left to decide →` with both), outlined in amber, which moves to the first one; the primary action beside it waits as a plain label, without border or fill. The count is the snapshot's `decision` and `review_note` blockers, with a review note an open Decision settles counted once with it. |
| Primary action | One button, described below; absent when the subject needs nothing from the user, and while the page cannot follow the server. |
| `⋯` | **Choose agent / model…** and **Support info…** (see [Team rail and terminals](#studio-team-rail)). |

The primary action is one of these:

| Label | When | Operation |
| --- | --- | --- |
| **Agree & Build** | A proposal awaits agreement. The server's agreement gate decides whether it goes through: the snapshot's `agreement` is `ready` when nothing blocks it (see [the agreement gate](#agreement-gate)). | [`confirm_intent`](#confirm_intent), which also queues the change to build. |
| **Agree without review** | The only thing left is the Skeptic's review (`agreement.state` is `skeptic_running`). | `confirm_intent` with `waive_skeptic: true`. |
| **Queue build** | The change is agreed and not queued. | [`set_build_queue`](#set_build_queue) with the change added at the end. |
| **Resume builds** | The change is queued while the queue is paused. | [`set_build_paused`](#set_build_paused) with `paused: false`. |
| **Ask Architect to refresh** | The agreed revision was drafted before a dropped build (`drafted_before_drop`). | `send_team_message` to the Architect. |
| **Approve & Merge…** or **Merge…** | A verification of the open build passed, or the approval is saved and the merge is blocked. | Opens **Verification evidence** (see [Verification evidence](#studio-verification-evidence)). |

A refused action shows `That did not go through: <message>`.

While a change you asked for on a step (any change but **Ask the
Architect**) is not in the design on screen yet, **Agree & Build**, **Agree
without review**, **Approve & Merge…**, **Merge…** and the revision banner's
**Adopt it** first ask you to confirm under the bar: `You asked the Architect
to change <n> step(s) (<names>), and the design does not show that change
yet.` Until then the bar draws such a button as a secondary one, its label
ending in `…` (`Agree & Build…`), so that the status leads. **Wait for the Architect** keeps the design as it is;
**Agree as it is**, **Review the merge** or **Adopt as it is** goes ahead.
The question goes away by itself once the design shows the change or the
action is no longer offered. On an agreed change, while the Architect has not proposed
a revision yet, a notice above the views says the same and that `The
Architect proposes it as a revision of this change, which a notice here
then offers you to review and adopt. Until you adopt it, the build and its
checks stay those of the agreed revision, and merging leaves your change
out.` On a change not agreed yet, it says `Agreeing now agrees to the design
as it is, without your change.` A step a waiting review note is about
carries a `Review note` mark, which opens the note in the **Needs your
decision** panel. The page keeps these requests for the change on screen only:
another change, or the revision proposed for it, starts with none.

### Views

**Flows** draws the subject's causal flows. Each step shows its kind label,
**Trigger**, **What happens** or **Reaction**, with `Branch:` and `Sees:` when
declared, badges such as `Needs approval`, `Outcome`, `Decision needed` and
`Decided`, who runs it and the contracts it uses, each verb once (such as
`Agent incident-commander · Calls correlator.get_correlation,
intake.read_error_spans`), and `Pending Architect update…` while the
Architect works on an answer. A card shows up to three lines of what happens
and three lines of who runs it and the contracts; the whole text is the
card's tooltip. When the flow is wider than its pane,
**Later steps →** and **← Earlier steps**, beside **▶ Step through** above
the canvas, scroll it by most of a pane; a side with nothing hidden keeps its control, out of
sight and disabled, for the keyboard. **Whole flow** beside them zooms the
canvas out to its pane (its width, and its height where the pane has a fixed
one), so that every step shows at once, and
then reads **Actual size**, which brings the canvas and its edges back. With
several flows, the `Flow` picker selects one, each named with `(<n> to
decide)` when it has open Decisions; an unfinished flow carries
`Incomplete`. The flow's name, **▶ Step through** and these controls head
the view; the **Needs your decision** panel (see
[Decisions and review notes](#studio-decisions)) sits under the flow. Where
the stage and the rail are side by side and the steps are drawn, the head
and the panel keep their places and the canvas scrolls between them; where
the stage scrolls as one, as on a phone, the panel follows the steps, and a
line above them, `Answer the next decision ↓` (`Decide the next review note
↓` when only review notes await the user), opens the first item that awaits
the user. A design without flows shows `No flow yet. The first flow
appears here once the Architect describes what the system does.`

- **▶ Step through** walks a flow example by example, one causal moment at a
  time (`Example`, **Back**, `Moment X of Y`, **Next**, **Stop**), lighting up
  the C4 containers and relationships each moment uses. While it walks, its
  controls sit above the canvas; where the stage scrolls as one they stay at
  the top of the view as the steps scroll under them, and where the steps
  are a list, only the row of `Example`, **Back**, **Next** and **Stop**
  stays, without the slider. The walk comes from
  the snapshot's `trace_ticks`. A step not yet bound reads `Not connected to a
  service yet`; a flow without an example reads `This flow has no example to
  step through yet.`
- A step's `⋯` button opens a change request: **Add a step after**, **Reword**,
  **Delete**, **Move to another area**, **Give its area its own service** or
  **Ask the Architect**, then **Send to the Architect**. The page sends it with
  `send_team_message` and a `studio_key` context naming the step and the
  gesture; the Architect revises the design. The page never edits the design.

**System (C4)** draws the C4 model with the `View` picker, **Reset layout** and
**Export SVG** (a download in the browser; nothing goes to the server). A
view opens fitted to the pane but never smaller than a readable size; a view
larger than that opens at its top left and scrolls. A view opens whole,
however small, on a pane narrower than 600 pixels (such as a phone's),
beside the flow in Split, where it is an overview of the system, and when
the subject's `changes` mark what it draws, so that every mark is in sight;
the user zooms in from there. **Zoom in**, **Zoom out**
and **Show the whole diagram** at the diagram's bottom right, and the `+`,
`-` and `0` keys, change the zoom; **Show the whole diagram** fits the whole
view whatever its size.
Dragging elements or resetting the layout saves it with
[`save_diagram_layout`](#save_diagram_layout): on a Change Card into that
card's layout, on the repository's design into the project's baseline layout.
While the repository's design has unwritten layout changes
(`baseline_layout_dirty`), **Write layout to diagram/layout.json** calls
[`write_baseline_layout`](#write_baseline_layout). Selecting an element on the
diagram opens its contract sheet: its specification (**Read the specification**), owned state,
Areas, methods (each with **Read in the design doc** when a document names
it), agents and agent tools, events, jobs and the clients it uses, and
`Ask the Architect about …` with **Send to the Architect**. **Services as a list** gives the same content without the
diagram.

**Design Doc** shows the Markdown documents under `docs/design/` in the
`Document` picker (`Overview`, `Services`, `Decisions`, `Other documents`) and,
read-only, the design's Go source (`Design source (read-only)`). Each
`@service`, `@method`, `@event`, `@client` or `@flow` reference is a button
that opens what it names. Without documents it reads `No design document is
written yet…`.

<a id="studio-decisions"></a>

### Decisions and review notes

Under the flow, the **Needs your decision** panel lists one row per
Decision of the design, flow by flow (the flow on screen first; each flow's
name, with `<n> to decide`, shows that flow), then, under `Review notes`,
one row per review note that awaits the user and that no open Decision
addresses, then `Notes that need nothing from you (<n>)` with where each
other note stands. A row reads `Decision needed`, `Decided`
(with the answer when there is room) or `Review note`, then the question or
the note's title on one line; a Decision that addresses a review note adds
a `Review note` mark after its question, and its name reads `Decision
needed, with a review note: <question>`. The panel's title reads `Needs
your decision` with what awaits the user (`12 decisions · 8 review notes`), open, or `Decisions and review
notes` and `all settled`, closed; it opens or closes on request, and the
user's choice holds while the subject is on screen. A row, a step's mark,
the bar's status and the Team rail's review line open the item in the
panel, with the keyboard on it, under `← All`, the item's place among the
items that await the user (`<i> of <n>`, where `<n>` is the bar's count),
**Previous** and **Next**, which step through those items; a Decision
already decided has no place, and **Previous** and **Next** step from it
through every row. While an item about a step of a flow is open (a
Decision's step, or the step a review note's `target_key` names), **Flows**
shows that flow, brings the step into view on the canvas without moving the
keyboard, and rings it in amber. Once the page took an answer or a
dismissal, the panel opens the next item that awaits the user, or its
list, only while the user is still where they gave it: the panel is open
on that item, **Flows** is on screen (on a small screen, on the Design
surface) with the same flow, and the keyboard is in the panel or on
nothing. A reply that lands after the user moved to another item, closed
the panel, chose another flow, showed another view or surface, put the
keyboard elsewhere, or opened another change changes nothing on screen.

An open Decision shows `Decision needed` or
`Decided`, the step it is about when it names one the flow draws (`About the
step “<summary>”.` and **Show the step**, which brings that step into the
middle of the view and moves the keyboard to it), the Architect's view
(`Architect:`) and, when a review note led to
it, the Skeptic's (`Skeptic:`). It lists one choice per option with the
structural changes the option declares, or `Changes nothing in the structure
of the system.` An option the Architect marked with `DraftOption` reads `Not
in the design yet`. An option whose changes can be drawn offers **Show on the
diagram**, which draws them dashed on **System (C4)** (`Showing “<option>” on
the diagram: dashed is proposed.`, **Stop showing**). **Something else** takes the user's own
words (`Say what you want instead`). **Answer** (or **Change the answer**)
calls [`answer_decision`](#answer_decision) with the option's label or the
user's words, bound to the revision on screen. The panel then says where the
answer stands:

| Answer status | Text |
| --- | --- |
| `draft` | `It is saved and not confirmed yet.` |
| `pending_architect` | `The Architect is updating the design for it.` |
| `options_updated` | `The options changed since you answered. Choose again.` |
| `superseded` | `The design changed since you answered. Confirm it or choose again.` |

The Studio calls the Skeptic's findings *review notes*. A note that an open
Decision addresses shows inside that Decision (`Skeptic:`) and nowhere else
in the panel: answering the Decision settles it. Under the Skeptic's words,
the Decision says where the note stands once it was dismissed or its target
changed (`Dismissed: <reason>`, `the design changed since the review`, or
both joined by ` · `), and, on a proposal while the note is a `review_note`
blocker, offers
**Dismiss with reason**, which calls
[`dismiss_skeptic_finding`](#dismiss_skeptic_finding) and leaves the
Decision on screen. A note the Skeptic leaves after the user agreed
appears with the next proposed revision.
Above the views, the newest draft's diagnostics read `<n> issue(s) the
Architect must fix before you can agree`, which opens on each one's file,
line and message: the agreement gate counts each one. The codes mean:

| Code | Means |
| --- | --- |
| `compile_error` | The design does not compile |
| `unresolved_key` | A name the design uses is not declared |
| `missing_c4_edge` | A call has no relationship on the diagram |
| `option_mismatch` | An option's changes are not in the design |
| `missing_doc_anchor` | A document names something the design does not have |
| `missing_service_doc` | A service has no specification yet |

Under `Notes that need nothing from you`, each note shows what the Skeptic found and where
it stands (`Awaiting the decision: …`, `Settled by the
decision: …`, `Not needed for agreement`, `Noted by the Skeptic`, or
`Dismissed: <reason>`), with ` · the design changed since the review` when
its target changed. On a proposal, a note is awaited exactly when the
snapshot's `agreement` lists it as a `review_note` blocker. Such a note that
no open Decision addresses is a row of its own; opened, it offers
**Dismiss with reason**: the user answers `Why does
this note not need a decision?` (up to 600 characters) and chooses **Dismiss
the note**, which calls [`dismiss_skeptic_finding`](#dismiss_skeptic_finding),
or **Keep it**. Opened, such a note is badged `Review note`, with its
title, what it is about (`About the step “<summary>”.`, or the Decision,
flow, area, service, event stream, job pool, diagram element or relationship
its `target_key` names, in any form `submit_design_review` accepts, such as
`<flow>/<step>`, `service:<key>`, `person:<key>` or a relationship's model
ID), the Skeptic's view and `Dismiss it if it does not apply, or ask the
Architect to settle it with a decision of the design.` When the user
answered a Decision on what the note is about (the Decision its
`target_key` names, or one on the step it names, in that step's flow) and
the server holds that answer as confirmed, that last line reads
`You answered the Decision “<prompt>” on it: <answer>. If that answer
settles the note, dismiss it with that reason; otherwise ask the Architect
to settle it with a decision of the design.`, and **Dismiss with reason**
opens with `Settled by the answer to “<prompt>”: <answer>` to send or edit.
Beside **Dismiss with reason**, the note offers **Ask the Architect**, which
sends the note's title and the Skeptic's view to the Architect
with `send_team_message`, about the change's newest revision (the proposal
waiting, if one is); the button then reads `Sent to the Architect`. Every
request the page sends the Architect is cut to `send_team_message`'s 3500
characters.

At the top of the **Changes** drawer, the change's details show its summary
under `Your request` (a first design, whose `compared_with` is `none`) or
`This change`, then `What you asked for` (left out when it says no more
than the summary), `The Architect's note`, `Keeps working` (the preserved
behaviors) and `Checked against` (the card-level examples).

The snapshot's `compared_with` says what the subject's `changes` are
measured against: `none` for the design in the repository and a first
change with no earlier design, `base_commit` (with `base_commit`) for a
change compared with the commit it started from, and `confirmed_revision`
for a revision proposed while the agreed one is built. When it is not
`none`, the details' `What it changes` says `<n> change(s), compared with
commit <short sha>.` (or `the revision agreed before it`), counting as the
bar's change switcher does, and lists each item of `changes` as
`<Added|Changed|Removed> <kind>: <title>`, with `(in <flow or service>)`
for an item inside one, or says `Compared with commit <short sha>.` and
`Nothing in the system changes.`; a service and the container it runs,
changed the same way, are one line, as the service, unless the
container's `before` or `after` says something the service's does not.
Under a line goes what the item said
and says, when the server gives it: an item's `after` (an added item) or
`before` (a removed one) as one line of text; for a changed item, `Before`
and `After` rows with the words that differ marked (struck out on `Before`,
underlined on `After`, each tinted). The server gives a changed item's
whole summary on each side, or, for a document, the lines the change takes
out (`before`) and puts in (`after`); a document change that only puts
lines in, or only takes lines out, shows them on one row, `Adds` or
`Takes out`. An item the server says nothing more about has its line
alone. The views mark the same items `Added` or `Changed`: a flow's title,
its steps and its Decisions in **Flows**, the elements and relationships of
**System (C4)** (a previewed option shows its own changes instead), each
service of **Services as a list**, the service, methods, agents, agent
tools, clients, event streams and job pools of a contract sheet, and the
documents of **Design Doc** (in the picker, `<title> · Changed`, and beside
the open document's path), which opens on the first document the subject
adds or changes. An item with `change: removed` is not in the
design on screen: each view lists the removed items of its part on a line
led by `Removed` (`<kind>: <title>`), and the diagram draws no mark for
them. When the subject changes nothing **Flows** draws (no area, flow,
step, branch or Decision, and removes no example), **Flows** says `This
change does not alter the flows. It makes <n> change(s) to the design.` on
one line, with **See the <n> changes** (**See the change** for one), which
opens the change's details in the **Changes** drawer with their `What it
changes` row at its top, and, when the subject adds or changes an element
or relationship a view of the diagram draws, **Show them on the diagram**
(**Show it on the diagram** for one), which selects the first one (preferring one the
view shown first draws), turns **System (C4)** to a view that draws it, and
opens its sheet. **System (C4)** names what the change removed from the
system as a whole (services, people, systems, containers, relationships,
event streams, job pools) above the diagram.

### Proposed revisions

When the Architect proposes a revision beside an agreed change, a notice
offers **Review the revision** (shows the proposed revision), **Adopt it**
([`confirm_intent`](#confirm_intent) at the proposed revision),
**Decline it** ([`decline_revision`](#decline_revision)) and **Back to the
build**. When the revision cannot be agreed yet, the notice says `Before
adopting it:` followed by the first blocker's message from the snapshot's
`agreement`. While the user looks at an earlier design, a notice says `You
are looking at the previous design.`

<a id="studio-changes-and-builds"></a>

### Changes and builds

The **Changes** drawer (from the change switcher in the bar) starts with
the open change's details and groups the project's Change Cards: `Being built`, `Passed · ready to merge`, or `Passed · earlier revision` when the open build's revision is no longer the change's agreed one (the open build, with
**Stop build…**, confirmed with **Stop the build** or cancelled with **Keep
building**, which calls [`drop_build`](#drop_build)); `Queued to build` (with
**↑**, **↓** and **Take out**, and **Pause the queue** or **Resume the
queue**, which call [`set_build_queue`](#set_build_queue) and
[`set_build_paused`](#set_build_paused)); `Waiting for your agreement`; and
`Agreed · not queued` (with **Queue build**). **+ New change** opens a form
whose **Send to the Architect** asks the Architect for a separate Change Card
(`send_team_message` with a `new_change` context).

Agreeing queues the change; the server starts the build in turn
([`start_build`](#start_build)). Notices about the start offer **Build now**
or **Retry build now** (`start_build`), **Retry build setup** (`start_build`
with `replaces`), **Start the agents** ([`start_team_agents`](#start_team_agents)),
**Ask Architect**, and **Restart build…** (`start_build` with `replaces`,
after **Restart build**; **Keep it** cancels). After a merge, the merged
branch holds the agreed design, which the server refuses to build again, so
the next step is a revision or another change. When an open
build of an earlier revision of the change holds the queue, the notice says
it can no longer be approved or merged and offers **Build the adopted
revision…** (`start_build` with `replaces` naming that build, after **Build
the adopted revision**; **Keep it** cancels).

While the build runs, the stage notice counts the slices (`N of M services
built and checked`); once the build passed, it says `Verified: the services
passed the accepted tests, run together` (`the project's stored verification
tests` when the run used the evaluator of the stored verification settings,
and `Verified: the service passed …` for a design of one service), or, once
someone approved the
result and it is not merged yet, `Verified and approved by <approved_by> ·
not merged into <branch> yet`. **Flows** and **System (C4)** badge each service with
its slice state: `Queued`, `Building`, `Builder needs you`, `1 finding` or
`N findings` after a failed check, or `Checked`. When the Tester's tests need changes, the page reads
[`get_test_findings`](#get_test_findings) and lists them under `What the
check of the Tester's tests found`.

<a id="studio-verification-evidence"></a>

### Verification evidence

**Approve & Merge…** opens **Verification evidence** for the build's runs
([`list_verifications`](#list_verifications) and
[`review_verification`](#review_verification)). It shows the selected run's
`Scenarios`, `What was verified` (`Candidate commit`, `Tests`, `Report
digest`, `Build`, `Stories`, `Required tests`, `Coverage`, and `Binaries`,
the folder the run built them in, when promotion settings are stored), and
any `Approval on record` with its `Service binaries (SHA-256)`. The final button
reads `Approve and merge into <target_branch>`
([`approve_and_merge`](#approve_and_merge)) or, once an approval is saved and
the merge was blocked, `Merge into <target_branch>`
([`merge_change`](#merge_change)). While the page reads the approval again,
the button is disabled with `Checking the approval again before landing…`.
**Check again** reads the change again. On a completed run that did not
pass, **Ask the Architect to fix it** sends the Architect, with the change and
its revision as context, either `The verification run <run_id> failed: the
test suite itself failed. Please help fix the change.` or `The verification
run <run_id> failed: <failed> of <required> required scenarios did not
pass. Please help fix the change.`, where `<failed>` counts the required
scenarios that did not pass (`required scenario` when `<required>` is 1).

### Try it live

From the build notice, **Try it live** opens the live target drawer
([`get_live_target`](#get_live_target) and
[`get_model_connection`](#get_model_connection)). It offers **Stop the live
target** ([`stop_live_target`](#stop_live_target)), **Ask the Builder to
start it**, and `Try a prompt draft` (`Service`, `What should the Builder
try?`, **Ask the Builder to try it**), which sends the Builder a message with
the optional service. With parallel Builders, a message to the Builder that
names no service is refused (`multiple service-scoped builders are
registered; specify service_key to message one`); the prompt-draft form's
`Service` names one. Under `Model`, **A provider** (`Provider`, `Model
name`) or **A model gateway** (`Gateway address (host:port)`) and **Use this
model** call [`configure_model`](#configure_model).

<a id="studio-team-rail"></a>

### Team rail and terminals

The conversation sits at the top of the Team rail: messages with **Reply**,
the activity row `#highbay-conversation-activity` (such as `Architect ·
Starting…`) with **Open terminal**, and the composer `#highbay-composer-form`.
While a build is open, `To:` (`#highbay-composer-recipients`) chooses the
Architect, the Builder, the Tester or the team, and a leading `@architect`,
`@builder`, `@tester` or `@team` does the same; otherwise messages go to the
Architect. With parallel Builders, the server refuses a composer message to
the Builder, because it names no service. The composer takes up to 3,500 characters and five attachments of
up to 5 MiB each (`Attach files or screenshots…`). Enter sends and
Shift+Enter adds a line; `↑` and `↓` recall earlier prompts.
`#highbay-conversation-maximize` toggles **Maximize** and **Split view**
(Escape restores), and `#highbay-conversation-resizer` resizes the rail by
mouse or keyboard. Below the conversation, each agent shows its state
(`Working`, `Starting`, `Needs you`, `Stopped with an error`, `Stopped`, `Not
started`, `Idle` or `Status unavailable`) and **Terminal** when it has one.

`⋯` → **Choose agent / model…** lists one card per role, the Architect, the
Skeptic, the Builder and the Tester, with **Refresh installed**
([`list_team_agent_options`](#list_team_agent_options)), **Save & start idle
workers** ([`start_team_agents`](#start_team_agents)) and, per role, **Restart
with selection** ([`restart_team_role`](#role-controls)). `⋯` → **Support
info…** lists recent operations ([`list_traces`](#list_traces)) with
**Refresh operations** and **Copy support info**.

The terminal drawer opens a tab per relevant role, attached with a
[terminal ticket](#terminal-stream). A Highbay-managed terminal takes input
and shows **Waiting for your input** when the agent needs the user; a
user-attached session is **View only**. **Split** shows two terminals side
by side at 1,280 pixels or wider, **Expand** and **Compact** resize the
drawer, **Jump to live output** returns to the end, and Ctrl+Shift+Escape
moves focus out of the terminal. A role without a terminal offers `Start
<role>` (`restart_team_role`). The drawer opens by itself, without taking
focus, when a managed agent starts working or newly needs the user.

Below 1,080 pixels, the Studio shows one part at a time, chosen with the tabs
**Design**, **Chat & team (n)** (the conversation with the Architect above
the Team rail's content; **Team (n)** when the page has no conversation) and
**Terminals**.

### What the page reads

The page keeps one [`wait_for_changes`](#wait_for_changes) read open and,
after each new version, reads `list_changes`, `get_team`,
`get_team_conversation` and the subject again
([`get_studio_snapshot`](#get_studio_snapshot), `get_change`, and for an
agreed change `get_build`, `list_verifications`, `get_live_target` and
`get_model_connection`; `review_verification` for a passed run;
`get_test_findings` while the Tester's tests need changes; `get_build` of
another change's open build; and `get_story_refresh` for the repository's
design). It pauses while the tab is hidden and, when the
server does not answer, shows `Reconnecting to Highbay server…` and retries
after 5 seconds, doubling up to 30 seconds. While it cannot follow the server,
the Studio offers none of its actions. When an **Update & Restart** request is
accepted, the page pauses this read and checks for the requested version with
its existing session. It offers **Reload** when the new version answers and
reads the Studio again before restoring its actions. Unsaved input stays in
the open page.

**What the page never does.** It never starts a live target or sends a prompt
draft to one: it asks the Builder. It never edits the design, proposes or
revises a change, or verifies a commit: it asks the Architect or the Builder.
It never shows prompt text or structural `diff` results.

**Browser policy.** The page is one fixed HTML document with no project
data, built from [`ui/checkpoint/`](../ui/checkpoint/). It sends only the operations
listed in `PAGE_OPERATIONS` in [`ui/checkpoint/build.mjs`](../ui/checkpoint/build.mjs),
whose request types and result validators are generated from the OpenAPI
description, and refuses an answer that does not match. A top-level browser
navigation to `GET /views` may come from any site when marked
`Sec-Fetch-Mode: navigate` and `Sec-Fetch-Dest: document`, including a browser
extension opening the link. This serves only that fixed document, with
`no-store`; the one-use credential stays in the fragment. Cross-site iframe
and fetch requests for the document are refused. The address/Origin checks remain in force,
and exchanging the link or using a browser session still requires
`Sec-Fetch-Site: same-origin`. The server sends this `Content-Security-Policy`:

| Directive | What the browser allows |
| --- | --- |
| `script-src 'sha256-<digest>'` | Only the page's one inline script; nothing is evaluated from a string. |
| `style-src 'unsafe-inline'` | Inline styles only; no style sheet loads. |
| `connect-src 'self' ws://<host:port>` | Requests to the page's own address and the WebSocket endpoint at its loopback address. |
| `default-src 'none'` | Nothing else: no images, fonts or frames. |
| `frame-ancestors 'none'` | The page is never framed. |
| `form-action 'none'` | No form submission. |
| `base-uri 'none'` | The base address cannot change. |

---

## Operation diagnostics

The server records safe summaries of the operations callers make, with no
collector to set up. In the Studio, open `⋯` → **Support info…** (showing
each span's caller role, safe failure summaries such as container-check
timeouts or engine errors, and **Copy support info**); agents use
[`list_traces`](#list_traces).

**What is saved.** Every call by an agent (the Architect, the Skeptic, a Builder or the Tester),
every operation that changes something, and the user's reads sent with `POST`
(`preview_architecture`, `diff`, `read_check_output`). The user's `GET` reads,
which the page repeats, are saved only when they fail with an error status or
a panic; refused reads, such as `forbidden` or `not_found`, are expected
answers and are not saved. `wait_for_changes`, `wait_for_builder_assignment`
and `wait_for_test_writer_assignment` are never saved. Each HTTP or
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

The [CI workflow](../.github/workflows/ci.yml) runs 15 Linux jobs on every
pull request. It executes complete ordinary tests, without `-short`, plus
product linking, every added build profile and generated-contract checks.
[Integration](../.github/workflows/integration.yml) adds one macOS job on pull
requests into `main`, exercising native process and filesystem
contracts. Pushes to `main` run the complete
pipeline: all 14 macOS ordinary jobs, the Linux checks, tagged journeys,
browser/Herdr suites and Docker checks. Nightly runs at 07:17 UTC and manual
full runs execute that same pipeline.

| Linux PR owner | Work |
| --- | --- |
| Eleven root groups | Two complementary control-plane page groups; two complementary groups of other control-plane tests; selected compiler tests from the test writer and design evaluator, plus each package's remaining tests; the Story-table generator CLI test and its complement; other packages outside/inside the concurrency-owner list. |
| Story and Incidents evaluator | All ordinary tests of the Story module and of the Incidents system test module (`examples/incidents/eval`), selecting each module's own Go toolchain. |
| Incidents | All ordinary tests of the Incidents system module with its module toolchain. |
| Build profiles | Ordinary product linking, then build and full vet for `e2e`, `scaffold`, `herdr`, `browser` and `e2e,docker`. The combined Docker profile includes its container tests; `docker` alone adds none. |
| Generated contracts | Formatting, concurrency-owner checks, TypeScript, root and target-prompt Goa regeneration, `highbay gen` of both Incidents modules, page consistency and Node consumer tests. |

[The root selector](../.github/scripts/test-root.sh) owns the complete Linux
partitions and the full macOS push/nightly/manual partitions. New roots, examples and
fuzz seeds belong to complementary groups. [The native selector](../.github/scripts/test-native.sh)
owns the macOS integration PR cases: process groups and signals, executable and descriptor
identity, physical paths and aliases, permissions, atomic rename, locks, staging,
and project-server start/stop. Its package owners and exact names keep portable
rendering, design, Story, test-writing and prompt logic on Linux for PRs; full
macOS push/nightly/manual execution still covers them. When a native boundary gains or
renames a test, update that selector in the same change. New packages retain an
owner in the complete suites, including packages without tests. Project page tests stay with the project package; control-plane page
names belong only to the page groups. The other plain packages run in a
group apart from the concurrency owners, which keep race instrumentation.
Every command uses `-count=1` and full vet. No job reruns the
same ordinary roots under an added tag.

Selected test runs must emit at least one named Go test, example or fuzz-seed
event. The [output guard](../.github/scripts/testcheck/main.go) preserves the original JSON stream and fails
when a stale selector runs nothing; packages without tests may still share a
run with tested packages. Explicit Bash pipeline failure handling preserves
the test command's own failures. Compiler-input preparation intentionally
compiles with no test execution and does not use this guard.

The integration workflow reuses the Linux workflow on pushes, nightly and
manual runs; integration PRs already receive those Linux jobs from their PR
workflow. The selected native macOS job runs before integration, including
Darwin-selected process, filesystem-alias and browser-opener behavior. Complete native root groups,
both nested-module jobs, generated checks and browser-profile vet run on pushes,
nightly and on manual full runs. Those events run only the complete native
owners, keeping execution separate from the selected PR job.

The trusted native compiler producers run only outside pull requests. Native
integration PR checks use restored archives directly; they do not wait for a
producer skipped by that event. Push/nightly/manual consumers wait for successful
producers. Parent and reused-workflow concurrency groups are distinct, so the
Linux workflow cannot cancel its integration caller.

One **Full / compiler-inputs** job per operating system prepares and publishes
module and compiler archives without running tests. Outside pull requests,
full-root groups wait for these producers, then restore their inputs; PR checks
remain independent read-only consumers. A missing module or compiler archive
triggers preparation of the committed and synthetic test-module closures (including
`sum.golang.org` verification tiles via `go mod tidy` without an initial `go.sum`)
for the ordinary partitions (`internal/testmodule` callers in `internal/testwriter`,
`cmd/highbay`, `internal/designeval`, `internal/diff`, and `internal/controlplane`;
real networked starter-template initialization in `highbay init` stays owned by
**Full / starter** and **Full / generation**),
the declared race/plain compilation,
CGO-free product dependencies and pinned Goa generator, then compiles Story,
Incidents and the Incidents test module with their own dependency versions and
plain/race selections, including the tagged acceptance tests. Only trusted non-pull-request
runs publish missing archives. A later test failure or timeout does not
invalidate these compiler inputs or prevent their reuse; checks still run
in their existing jobs. Producers have a separate 20-minute backstop; the full
root jobs keep their 30-minute backstop and package alarms. Preparation and
tests each have their own job budget. These bounds are not measured
completion times. The archive version changes when this declared closure
changes; an immutable archive cannot gain missing inputs after an exact hit.
No arbitrary first-finishing shard can save an incomplete common
closure. Archive keys include the exact Go toolchain, operating system and
architecture, module inputs, starter templates and published fixture versions;
compiler keys also include the hosted OS image family and race profile. Module
archives remain separate from compiled-package archives. Base-branch pushes
populate archives that pull requests can restore; private project state and
credentials are never cached.

The producer's macOS and Linux dependency lists contain only standard-library
native inputs: `net`, `os/user`, `runtime/cgo` and the race runtime. The
Incidents modules add no other native input. Go's own action keys include the
Go toolchain, compiler options and C compiler identity. The archive uses the
OS image family (`ImageOS`), allowing concurrently served weekly image builds
with the same system ABI to share it. Go does not detect arbitrary external
C-library changes; adding such a dependency requires reviewing its native
profile and archive key before sharing compiled inputs across image builds.

Each job summary reports module and build archive hits separately. Missing
inputs, dependency/toolchain/template/image changes, expiry or eviction can
cause a cold or partial restore; those durations are reported separately.
Cache restoration never skips a check. Both pull-request Linux checks and
full suites use `-count=1`, while retaining Go's compiled-package cache.

Race instrumentation follows
[the production concurrency owners](../.github/race-packages.txt).
The wrapper uses Go's active `TestGoFiles` and `XTestGoFiles` metadata to
instrument listed packages with tests. A listed package without tests still
builds and vets in the plain group; adding its first test automatically
selects race instrumentation. The cold producer uses the same selection.
[The syntax check](../.github/scripts/racecheck/main.go) rejects handwritten
production goroutines, synchronization imports or channel operations outside
that list, and rejects listed owners that no longer contain them. It checks
platform-specific files too, excluding generated code, test programs and
fixtures. Other packages run without instrumentation. Generation, starter,
whole-journey and Docker e2e jobs retain `-race` until comparable warm
measurements justify a change. Verification's orchestration package has no
production concurrency; its supervisor, candidate and suite owners retain
race coverage.

The five-minute warm target includes setup, restore, tests and scheduling
rather than test output alone. The full-root 20-minute package alarms and
30-minute job bounds remain cold/hang backstops; generated checks retain their
five-minute bound and profile compilation its ten-minute bound. These are
execution limits, not measured completion times. Cold measurements and warm
runs must be reported separately; a restored archive never substitutes for a
check or proves five-minute feedback.

To run one full-root group locally:

```sh
CI=true bash .github/scripts/test-root.sh cli-first </dev/null
```

The **Full / docker-check** job stays in the integration workflow on trusted
pushes, nightly and manual runs. On Ubuntu with its Docker engine, it runs the
intact dependency-repair journey through one server, the three-service Studio
journey (`TestStudioThreeServiceJourney`), then the container owner's
`TestContainerEngineEndToEnd` and `TestLocalEngineContainerLifecycleFacts`.
It keeps `-tags=e2e,docker`, race instrumentation, the dependency-repair
journey's 40-minute package alarm, the Studio journey's 25-minute alarm, the
container owner's 20-minute alarm and the 50-minute job backstop. Pull requests do not execute this job automatically. To run the
journey locally with a running Docker engine:

```sh
go test -race -count=1 -timeout 40m -tags=e2e,docker -run '^TestCheckProjectRepairsDependenciesOnOneServer$' ./cmd/highbay </dev/null
```

### Committed test module profiles

CI downloads the root module requirements and these committed profiles before
running their respective full-suite partitions:

- `internal/project/testdata/story-fixture` pins the Story and Goa target graph
  for the succeeded Story page test.
- `internal/project/testdata/story-evaluator` pins the evaluator graph for that
  Story target, with a relative replacement pointing to the target profile.
- `internal/testmodule/testdata/goa-goaai-dsl` pins the target graph for a
  design importing the Goa and Goa-AI DSLs, used by the architecture preview
  test.
- `internal/testmodule/testdata/goa-goaai-evaluator` pins the evaluator graph
  for that target and replaces it with the adjacent target profile.

Each test copies its target into a private workspace, checks the design and
module list with fetching disabled, and runs the real evaluator. Missing inputs
fail with a fixture-input diagnostic. These profiles describe the fixed graphs
rather than copying unrelated root requirements.

After changing the root Story, Goa, Goa-AI, or Model requirements, update the
matching versions in the profiles and refresh their checksums. For example,
with the root requirements currently in this repository, run:

```sh
GOWORK=off go -C internal/project/testdata/story-fixture mod edit -require=github.com/goadesign/highbay/story@v0.0.0-20261129213426-ab9461376076 -require=goa.design/goa/v3@v3.36.1-0.20261127003656-164e9345c403 </dev/null
GOWORK=off go -C internal/project/testdata/story-evaluator mod edit -require=github.com/goadesign/highbay/story@v0.0.0-20261129213426-ab9461376076 -require=goa.design/goa/v3@v3.36.1-0.20261127003656-164e9345c403 -require=goa.design/goa-ai@v0.91.0 </dev/null
GOWORK=off go -C internal/testmodule/testdata/goa-goaai-dsl mod edit -require=goa.design/goa/v3@v3.36.1-0.20261127003656-164e9345c403 -require=goa.design/goa-ai@v0.91.0 </dev/null
GOWORK=off go -C internal/project/testdata/story-fixture mod download all </dev/null
GOWORK=off go -C internal/project/testdata/story-evaluator mod download all </dev/null
GOWORK=off go -C internal/testmodule/testdata/goa-goaai-evaluator mod edit -require=goa.design/goa/v3@v3.36.1-0.20261127003656-164e9345c403 -require=goa.design/goa-ai@v0.91.0 </dev/null
GOWORK=off go -C internal/testmodule/testdata/goa-goaai-dsl mod download all </dev/null
GOWORK=off go -C internal/testmodule/testdata/goa-goaai-evaluator mod download all </dev/null
```

Replace the versions above with the new root requirements and commit the
updated module files and checksums. Run both tests with fetching disabled to
check the actual evaluators against the updated inputs.

All tagged full suites run on integration-branch pushes, nightly at 07:17 UTC
and on a manual **Run workflow** request (`CI=true gh workflow run integration.yml --ref <branch> </dev/null`).
Manual dispatch requires `integration.yml` to exist on the repository's default
branch, even when `--ref` names another branch. Scheduled runs also require the
workflow on that branch and execute its latest commit. Until then, full coverage
comes from an integration-branch push or a rerun of that push run.
This runs the verifier, generation, starter, journey and Incidents acceptance
suites alongside complete native ordinary coverage. Once manual
dispatch is available, it can check a candidate head before merging. Tagged jobs
select only their named roots: ordinary CLI, verifier and scaffold tests belong to the full
root partitions, and ordinary acceptance tests belong to the ordinary
Incidents evaluator owner. The separate journey job, on Ubuntu with Docker and
Temporal, owns the whole-project journey and the stored-evaluator Studio
journey (`TestStudioStoredEvaluatorJourney`); the verifier retains its macOS and
Linux profiles. The workflow lists
each selected set explicitly, so adding a build tag does not rerun ordinary
tests in another job. **Full / generation** uses a
60-minute package alarm and a 70-minute job backstop for the suite's project
compilations on slow runners, including cold builds. The job limit also
covers setup and downloads. These are execution bounds, not measured
completion times or a reduction in compilation work.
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

The **Full / opt-in (Linux)** job runs the named native browser tests and the
isolated Herdr server lifecycle on integration-branch pushes, nightly and on
manual full runs. The Linux PR profile job compiles and vets both tagged profiles. The scheduled job requires
hosted Chrome, Node 26 and digest-checked Herdr Core 0.1.22. Missing tools fail setup.
Its explicit browser roots cover page policy and sessions, phone layout, build
and test review, keyboard access, and browser cleanup after its parent ends.
They execute independently of ordinary project tests. The Herdr root, `TestHC`,
runs Herdr Core and Highbay server with isolated state and fixture
window and team effects; it starts no coding agent or model. Each package command
has a five-minute alarm and the job has a ten-minute backstop. These bounds are
not measured completion times. The complete selected set is in
[the integration workflow](../.github/workflows/integration.yml).
The page-policy journey covers browser session recovery, vertical Story journeys without horizontal overflow, and phone-width layout down to 375 pixels.

Local native checks need Chrome or Chromium and Node 22 or later. Set
`HIGHBAY_TEST_BROWSER` when the browser is not installed in a standard place.
For example, run the phone layout contract with:

```bash
go test -race -count=1 -timeout 5m -tags browser -run '^TestTeamAndBuildAtPhoneWidth$' ./internal/project </dev/null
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
│   ├── changes.go               # The change list and the Studio's waiting read
│   ├── builds.go                # Builds, slices and the Builders' and Tester's assignments
│   ├── build_start.go, build_queue.go # A build start's outcome and refusals; the build queue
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
│   ├── traceview/               # The saved operation diagnostics
│   ├── genpublish/              # Atomic replacement of generated folders
│   ├── targetprompt/            # Generated client of the live target prompt contract
│   ├── procgroup/               # Process groups for the commands Highbay starts
│   ├── abspath/, renameat/, shquote/, gitenv/, modelsettings/ # Paths, atomic renames, shell quoting, Git and model provider environment
│   └── testmodule/              # Go module fixtures for tests
├── story/                       # The Story language (dsl/, expr/) and Pulse (pulse/), a separate Go module
├── ui/checkpoint/               # Views page source; build.mjs writes checkpoint.html, its types and its script digest
└── verify/
    ├── candidate/               # Builds and runs agent-written code: pinning, environment, process groups
    ├── service/                 # Listener contract between generated service commands and verification
    ├── suite/                   # The evaluator suite command contract (suite.Main) and its run infrastructure
    └── targetprompt/            # Prompt endpoints a live target mounts
```
