# Highbay Reference

**[← Back to README](../README.md)** · **[← How Highbay Works](HOW_IT_WORKS.md)** · **[← Golden Path Architecture](ARCHITECTURE_PLAYBOOK.md)**

---

This page is for a user or an agent who needs one exact contract: a command,
an operation, who may call it, what it returns and how it refuses.
[How Highbay Works](HOW_IT_WORKS.md) explains the journey step by step.

## Terminology at a Glance

| Term | Meaning |
| :--- | :--- |
| **The user** | The person who describes the goal to the guide. Only the user confirms a change, starts a build, approves a result and requests a merge, on the views page: the page the server serves to the user's browser, which the README and How Highbay Works call the page. |
| **The server** | The project's Highbay server: one per project folder, started by the guide's first Highbay call or by `highbay`. It keeps the Change Cards, builds, verification runs and approvals, and it serves the operations below over HTTP and MCP. |
| **Herdr Core** | The local terminal runtime. Highbay uses `hc` to run the agents and displays their terminals in the browser. |
| **Chorus** | The local service that carries messages between you and the agents. `chorus watch` waits for the agent's next message. |
| **The guide** | The agent the user talks to. It writes the Story and proposes and revises changes. |
| **The builder** | The agent that writes the application's code, tries prompt wording on a live target and asks the server to verify its commit. |
| **The test writer** | The agent that writes one test per finished flow, in its own working copy of the project, and reports when they are finished. |
| **Story** | A description, in the project's Go design, of what the system does, written with the [`story`](../story/README.md) language. |
| **Flow** | One path through a Story: who does what, step by step, ending in an outcome. A flow with a start, an outcome and no open question is *finished*; each finished flow requires one test. |
| **Change Card** | The saved record of one change: the request, the guide's summary, its questions and the user's answers, examples, preserved behaviors, the Story and design it was made from, and any approval. |
| **`request_revision`** | The SHA-256 hex digest of a Change Card's content, including its design source and Story. Previews, builds, verification runs and approvals name the revision they are for, so editing the agreed answers or examples, or adopting another revision, leaves them attached to the earlier revision. |
| **Agreed revision** | The confirmed revision of a change, the one *in force* (`in_force: true` on builds and assignments). It stays in force while the guide's proposed revision waits beside it. |
| **Proposed revision** | A revision the guide saved beside an agreed change. The user adopts or declines it on the views page. |
| **Build** | The user's decision to build one agreed revision as the project's one open build (numbered `n`, with `taking` state `building`, `passed`, `merged` or `dropped`). It saves that revision's Story, design, base commit and confirmed answers, examples and preserved behaviors, and gives the builder and the test writer their assignments. |
| **The build working copies** | Linked Git working copies of the project at `.highbay-build` on `highbay/build-<n>` (where the builder works and commits) and `.highbay-tests` on `highbay/tests-<n>` (where the test writer works and where Highbay commits accepted tests). |
| **Evaluator** | A test program that follows the [evaluator suite command contract](#evaluator-suite-command-contract): it declares its scenarios, runs them against the application's binaries and prints a report. Highbay generates the evaluator of a Highbay test module, such as the one the test writer works in, from that module's tests; stored verification settings name an evaluator the user maintains. |
| **Scenario** | One named test in an evaluator, such as `starts_and_listens`. A report gives each scenario's outcome: passed, failed, not run or a harness error. |
| **Tests commit** | The commit at which Highbay accepted a build's tests, or the evaluator commit named in stored verification settings. Verification runs those tests. |
| **Stored verification settings** | An evaluator the user stores with `highbay verification set`. With them, every change verifies with that evaluator and builds add no test writer. |
| **Live target** | A running copy of the application, built from a commit by the server, on which the builder tries prompt wording. Highbay never changes an application the user runs or deployed. |
| **Hidden scenario** | A scenario whose name, inputs, checks and logs are never shown to the builder. An evaluator marks it with the tag `holdout`; the builder sees it only as `holdout-N`. Tests written by the test writer may not use the tag. |
| **Run directory** | The private folder that holds one verification run: its request, its state, its report digest and its full output (`executor.log`). |
| **`CP1` – `CP5`** | The checkpoint labels used in operation descriptions and the server's status lines: **CP1** agreeing the change, **CP2** previewing the architecture, **CP3** trying prompt wording on a live target, **CP4** verification, and **CP5** approval. |
| **`input_binding`** | For one tool an agent in the application uses: its generated input schemas and the fields the compiler marks as injected. It describes the declared choices, not what the running application installed. |

---

## Prerequisites

| Need | Why | How to get it |
| --- | --- | --- |
| **macOS or Linux** | Highbay runs the code the agents write (the design at each refresh, candidate builds, the candidate service, test listing, and the test program) as ordinary processes with your file and network access. Verification gives the test writer's accepted test program only `PATH` and `TMPDIR`; a live target also gives it a target key and a model gateway, without provider settings (see [`verify_change`](#verify_change) and [`start_live_target`](#start_live_target)). With stored verification settings, the operator's evaluator receives provider settings. Running as you, these programs can still read keys your other programs hold. `check_project` runs the project's tests in Linux containers (see **Docker** below). | — |

| **Go 1.27.3 or later** | `highbay` is a Go program, and the project's checks use Go. Highbay runs Goa with each module's own versions, so no `goa` binary is needed. | [go.dev/dl](https://go.dev/dl/) |
| **Highbay** | The `highbay` command. | [Install](../README.md#install) lists Homebrew, npm, shell, and Go installation. |
| **Herdr Core 0.1.22 or later** (`hc`) | Runs the agents' interactive terminals. | `highbay up` verifies and installs it if needed. |
| **Chorus 1.2.0 or later** | Carries project messages and handles the guarded wake for an agent's terminal. | Installed by Homebrew or npm with Highbay. `highbay up` installs it if needed. |
| **A coding agent** | The guide helps you plan a change. One installed agent family can also fill both worker roles. | Run `highbay up` to register Highbay with installed clients. |
| **Git 2.45 or newer**, with a name and address | Startup requires support for `--no-lazy-fetch`, so Highbay's Git reads do not download missing objects. Every build needs the project in a Git repository with a first commit and a Git name and address, with or without stored verification settings, and so does verification, which needs the build. Without stored verification settings, live targets need the repository too. Highbay records accepted tests, and any uncommitted files a working copy holds when it joins a new build, as commits under your Git identity. | Install Git 2.45 or newer on `PATH`; `git config --global user.name …` and `user.email …` configure its identity. |
| **Docker** (Docker Desktop, or another local engine on a `unix://` socket) | `check_project` and `update_dependencies` run Go in Linux containers. The first check pulls `golang:1.27.3`. | [docker.com](https://www.docker.com/) |
| **Temporal CLI** | Only to run the Orders evaluator, which starts a local Temporal server for its scenarios: when Highbay verifies the Orders project or starts a live target of it, when `highbay verify` runs that evaluator, and in the full-suite tests that run it (the `examples/orders` acceptance suite and the `e2e` tests of `./internal/verify` and `./cmd/highbay`). | `brew install temporal` |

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

The guide can call [`open_views`](#open_views) to open a new session for the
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
pinned Temporal development server in the same tools directory. These flags install
only the requested tools. Add `-yes` when running without a terminal.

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
Gemini CLI, Windsurf and GitHub Copilot CLI. On macOS and Linux, setup also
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
project state or starting a server. A guide's first tool call or resource
read starts or attaches to the project's server, hands over allowlisted
provider settings from its environment, and attaches the current session as
the guide. A matching Herdr Core terminal becomes available in the browser.
The guide calls [`open_views`](#open_views) to open the page and find the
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
`.highbay-build` or `.highbay-tests`, including nested modules, connects only as
its registered worker role. Binding requires a running server, a matching
role registration and a readable credential; it does not check whether the
role currently has an active assignment. Assignment tools enforce their own
build requirements. A binding failure never starts a server or falls back
to guide access.

<a id="highbay-serve"></a>
<a id="hbay-and-hbay-stop"></a>
### `highbay` and `highbay stop`

Run `highbay` in a project folder to start or attach to its server and open a
fresh views page. It prints the folder and server address after opening the
browser. The first start also prints
`Started a Highbay project for this folder. Moving or renaming this folder starts a new project.`
The first message to the guide starts one when needed. See [team operations](#team-supervision).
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
in that folder or its parents, so running `highbay` inside a project the guide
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
Management can check identity and status, read team metadata, attach a guide,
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

Creates a starter project in `<dir>`: a Goa and Goa-AI service with a
`goa.design/model` architecture, and a test module in `<dir>/eval`. The
project is blank unless `-example` asks for Highbay's worked example. It
resolves dependencies, generates each module's code with the generator
[`highbay gen`](#highbay-gen) uses, runs `go vet ./...` and
`go test ./...` in both modules, and prints the commands that make the first
commit and start `highbay` in the project. It builds the project in protected
temporary storage on the destination's file system and moves it to `<dir>` in
one step only when everything succeeded; a failure or interrupt leaves `<dir>`
absent, and it never replaces an existing entry.

- `-dir <path>`: the folder to create; it must not exist *(required)*.
- `-module <path>`: the service's Go module path, such as `example.com/shop`
  *(required)*. Its last element names the service and must be a lowercase Go
  identifier (`^[a-z][a-z0-9]*$`, not a Go keyword or `main`).
- `-highbay-version <version>`: the exact semantic version of
  `github.com/goadesign/highbay` that `eval/go.mod` requires. It defaults to the
  version the `highbay` binary was built from and is required for a `(devel)` or
  `+dirty` build; `latest` and branch names are refused.
- `-example`: create Highbay's worked example instead of the blank project.
- `-yes` authorizes installation of the pinned protobuf tools if the starter's
  design declares a gRPC transport.

**What the blank project holds.** The service in `design/design.go` has no
methods, and `cmd/<name>` serves it on `-listen <host:port>` with nothing
mounted. `design/model.go` declares the service's one container.
`design/story.go` imports the Story language and declares no Story. The
service's `go.mod` requires the Story language's module,
`github.com/goadesign/highbay/story`, at the version Highbay itself requires.

`eval/` is the test module. Its suite declares one scenario,
`starts_and_listens`, tagged `repair`: it starts the program and checks that
it accepts connections. Its Story table, `eval/design/story_tests.go`, has no
row, because the Story has no flow. Its hand-written parts are `eval/design`
(its own copy of the service's public contract and the scenario, apart from
the Story table) and `eval/acceptance` (the scenario's implementation and the
program's entry points); its program, `eval/gen/cmd/<name>-evals`, is
generated with the rest of `eval/gen/`. This test module is the layout builds
and verification rely on. Its `Live` and `LiveThroughGateway` functions
refuse, because the service calls no AI model yet: a change that adds an
agent replaces them to implement the
[live target prompt contract](#live-target-prompt-contract).

**What the worked example holds.** With `-example`, `cmd/<name>` runs a
`helper` agent that prices items through a tool and reaches a model through
`-model-gateway <host:port>`; it registers the prompt `<name>.helper.system`.
`design/story.go` declares a Story with one finished flow, `prices-cookie`.
The test module's suite declares three scenarios, all tagged `repair`
(`prices_tea`, `unknown_item` and `prompt_override_reaches_model`), and its
Story table adds `prices_cookie`, the test the Story's finished flow
requires, which the method `PricesCookie` of `eval/acceptance` implements.
The module runs these scenarios against a scripted model (`eval/scripted`)
and implements the live target prompt contract.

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
written by the test writer:

| Field | Meaning |
| --- | --- |
| `candidate_repo`, `candidate_module` | The repository and module folder of the application. |
| `binaries` | Binary name to package path, such as `{"orders": "./cmd/orders"}`. |
| `suite_repo`, `suite_commit`, `suite_module`, `suite_command` | The evaluator's repository, full commit ID, module folder and program package. |
| `timeout` | A positive duration for one run, such as `"30m"`. |

With stored verification settings, every change verifies with that evaluator,
builds add only the builder, and live targets run that evaluator. Without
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
the run built, whose folder the run's Proof view shows, into the release
folder that the promotion settings name, in a folder named after the commit,
or remove the promotion settings". **Verification results** shows the selected
run's actual source folder under **Binaries built by this run**, as selectable
code; the blocked-approval notice and merge error panel repeat it. Without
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
design declares Stories. Then it writes one
summary line to standard error, such as
`highbay: "orders": 3 container(s), 2 boundary edge(s), 1 agent policy(s), 4 tool contract(s)`.
It needs no server, no Change Card and no model key. Interrupt and termination
signals cancel it; it removes its temporary folders before exiting, or names
one it could not remove.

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

Regenerates a design module from its `design/` and replaces `gen/` in one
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
| Declares a Model design in `diagram/` | `diagram/design.json` for the C4 views. A system with service designs also gets the typed clients declared by C4 relationships under `services/<caller>/clients/<package>/` and `gen/highbay_imports.json`, which records each service's generated import paths. Each client has private request and result types and a `mocks/` package. A client for an external system starts with an editable `client.go`. Later runs read those interfaces and update the mock. |
| Declares agents | `AGENTS_QUICKSTART.md`, Goa-AI's guide to the design's agents and tools. Highbay replaces its parts that name commands to run with steps that use Highbay's operations, and replaces its evaluation section when the design declares no evaluation suite. |
| Is a Highbay test module: its path is `<service module>/eval`, its design declares exactly one evaluation suite, and it has an `acceptance` package | The program `gen/cmd/<service>-evals/main.go`, built from the generated tests and the `acceptance` package's `Name`, `Hooks`, `New`, `Live` and `LiveThroughGateway`. A missing scenario method then fails to compile. Every run declares the environment `scripted-model`. `AGENTS_QUICKSTART.md` gains a section naming those five names. |

Generation uses the Goa and Goa-AI versions that the target module resolves.
For gRPC designs it uses the pinned protobuf compiler and Go plugins to
produce `.pb.go` files in addition to `.proto` files. Install these tools
ahead of a project-server operation with `highbay up -protobuf -yes`.
HTTP and MCP generation can run without protobuf tools.
An HTTP relationship can call typed unary and server-sent event endpoints.
When a method declares both unary and streaming results, the relationship's
client opens the stream.
Multipart and raw-body endpoints require a caller-specific codec. Studio
flags relationships that select these endpoints, and `highbay gen` refuses
to generate their clients.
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

In a C4 test module, the generated `gen/topology` package starts an isolated
copy of the services for each scenario. The test writer supplies fake handlers
for outbound external relationships through `topology.ScenarioOptions`.
Goa services in `eval/design/externals.go` give those fakes typed service
interfaces. Without an authored fake service, the same option takes an
`http.Handler` or a function that registers services with a
`grpc.ServiceRegistrar`, depending on the relationship's transport.
When a C4 MCP client calls a service whose MCP URL contains a required path
parameter, the options also carry that parameter. For example, a call to
Alerts at `/organizations/{organization}/mcp` uses
`ScenarioOptions.AlertsMCPOrganization`. Startup rejects a missing value.
The test writer supplies the same options for the interactive copy through
`acceptance.LiveOptions()` when the design needs these inputs.

`generate_code` writes the same files. A Highbay test module's Story table,
`design/story_tests.go`, is a source file of its design, so regenerating the
module keeps the tests the table requires (see
[builds and assignments](#builds-and-assignments)).

<a id="hbay-verify"></a>
### `highbay verify`

An operator tool that checks a commit without a server. It clones the
committed application and evaluator into a private work folder, builds the
application's binaries and the evaluator's program, runs
the evaluator with the caller's shell environment unchanged (unlike
[`verify_change`](#verify_change) on written tests, which gives only `PATH` and
`TMPDIR`), writes the full report to `<report-dir>/<digest>.json`, and
prints the builder view of the report (hidden scenarios shown only as
`holdout-N`) to standard output. Then it writes one summary line to standard
error, such as
`highbay: verification report did not pass: 1/3 scenarios passed; failed: 1, not run: 1, harness errors: 0; not passing: "production_rollback_requires_approval", "staging_rollback_succeeds" (report 4f2c…)`.
It exits 0 when the report completed and passed, and 1 otherwise.
A report that did not pass is written and printed before the command exits
non-zero; a setup or build failure prints no report. Omitting a required flag
fails with `highbay: verify requires <flags>`.

To verify the current commit of a Highbay project (`shop`, with the test module in
`eval/` and generated evaluator `./gen/cmd/shop-evals`) from its repository root:

```sh
VERIFY_DIR="$(mktemp -d)"
WORK_DIR="$VERIFY_DIR/work"
REPORT_DIR="$VERIFY_DIR/reports"
highbay verify \
  -candidate-repo . -candidate-commit "$(git rev-parse HEAD)" -binary shop=./cmd/shop \
  -suite-repo . -suite-commit "$(git rev-parse HEAD)" -suite-module eval -suite-command ./gen/cmd/shop-evals \
  -request-revision starter -work-dir "$WORK_DIR" -report-dir "$REPORT_DIR" -builder-view
```

To verify your merged branch in a separate run against the tests of a build
(even if your branch also holds later edits to `eval/`), open **Verify the
merged branch from the terminal** on **Approve** or **Build** after merging:
- When a matching merge receipt is loaded, the template binds
  `-candidate-commit` to that resulting merge SHA; otherwise check out the
  merged branch and run from its repository root so
  `-candidate-commit "$(git rev-parse --verify HEAD)"` checks its current
  commit.
- Replace `SERVICE` with your service name and adjust `-candidate-module` or
  `-suite-module` if your service or test module lives outside the default
  directories. When the project uses stored verification settings instead of
  written tests, run `highbay verification show` to fill in the candidate and
  evaluator flags (including one `-binary` flag per candidate binary).
- When crafting the command manually, read the full `<request_revision>` and
  `<tests_commit>` from **Verified inputs and digests** on **Approve** (or the
  accepted tests commit and build revision details in **Build**).

| Flag | Meaning |
| --- | --- |
| `-candidate-repo <path\|url>` *(required)* | Repository holding the application. |
| `-candidate-commit <sha>` *(required)* | Full commit ID to build. |
| `-candidate-module <dir>` | Module folder inside the repository (default `.`). |
| `-binary <name=package>` *(repeatable, at least one)* | Binary name and package path, `.` or `./…`, such as `shop=./cmd/shop` or `orders=./cmd/orders`. |
| `-suite-repo <path\|url>` *(required)* | Repository holding the evaluator. |
| `-suite-commit <sha>` *(required)* | Full commit ID of the evaluator. |
| `-suite-module <dir>` | Evaluator module folder (default `.`; `eval` for a Highbay test module). |
| `-suite-command <package>` *(required)* | The evaluator program's package, such as `./gen/cmd/shop-evals` for a Highbay test module or `./cmd/orders_acceptance-evals`. |
| `-request-revision <digest>` *(required)* | The `request_revision` recorded in the report. Without a Change Card, any label works if `highbay approve` gets the same one. |
| `-work-dir <path>` *(required)* | A missing or empty operator-owned folder for this operation's checkouts, scratch, outputs, evidence and Go build cache. It is kept after the run, so retrying or running again requires a new or emptied `-work-dir`. Suite evidence can name hidden scenarios: keep this folder separate from builders' working copies and do not show it to builders. Programs running as you retain your file access. Relative paths resolve from the caller's directory. |
| `-report-dir <path>` *(required)* | Where the full report is written; keep it from the builder when scenarios are hidden. |
| `-timeout <duration>` | Limit for the run (default `0`, no limit). A stopped run prints any partial report the evaluator saved and exits non-zero; a partial report can pass. |
| `-builder-view` | Default `true`. `-builder-view=false` prints the full report and names hidden scenarios in the summary. Failures go to standard error in either view; do not show them to the builder. |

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
        Binaries:       []string{"orders", "orders-worker"},
        MaxConcurrency: 4,
        Declare:        declare,
        Suite:          newSuite,
    })
}
```

1. **`--describe`.** The program prints its declaration and exits 0, without
   candidate binaries:
   ```json
   {
     "id": "orders_acceptance",
     "environment": "sim",
     "scenarios": [
       {"id": "store_credit_within_limit", "tags": ["repair"]},
       {"id": "other_customers_order_refused", "tags": ["holdout"]}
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
   `pinned["orders"].Evidence("orders")`, which `highbay verify` compares with the
   digest it measured; missing or different evidence makes the scenario a
   `harness_error`. The builder view then says in one fixed sentence which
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

[`examples/orders-eval/cmd/orders_acceptance-evals/main.go`](../examples/orders-eval/cmd/orders_acceptance-evals/main.go)
and [`examples/orders-eval/acceptance/hooks.go`](../examples/orders-eval/acceptance/hooks.go)
are a complete example.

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
| The user | A browser session from the views page | Agreeing changes, building, approving, the live target's model, and the team's conversation, agent startup, and terminals |
| The guide | Its agent credential | Writing the Story and proposing and revising changes, and creating the project |
| The builder | Its agent credential | Code, checks, live targets and prompt drafts, and asking for verification |
| The test writer | Its agent credential | Reading its test assignments and reporting them finished |
| Management | The server's local management credential | The server and its team, never a change |

One table decides which caller may call each operation. It governs HTTP
calls, MCP calls and MCP discovery, so an agent's tool list shows only what
its role may call. Every resource belongs to the project's owner, the
operating system account that created the project; the user and the agents
all act for that owner.

| Operation | User | Guide | Builder | Test writer | Management | Offered as |
| --- | :---: | :---: | :---: | :---: | :---: | --- |
| [`list_changes`](#list_changes) | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`wait_for_changes`](#wait_for_changes) | ✓ | | | | | HTTP |
| [`get_change`](#get_change) | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`propose_change`](#propose_change) | | ✓ | | | | MCP tool and HTTP |
| [`revise_change`](#revise_change) | | ✓ | | | | MCP tool and HTTP |
| [`confirm_intent`](#confirm_intent) | ✓ | | | | | MCP tool and HTTP |
| [`decline_revision`](#decline_revision) | ✓ | | | | | MCP tool and HTTP |
| [`refresh_story`](#refresh_story) | | ✓ | | | | MCP tool and HTTP |
| [`get_story_refresh`](#get_story_refresh) | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`update_draft`](#update_draft) | | ✓ | | | | MCP tool and HTTP |
| [`highbay://golden-path`](#mcp-resources) (`golden_path`) | ✓ | ✓ | ✓ | ✓ | | MCP resource and HTTP |
| [`open_views`](#open_views) | ✓ | ✓ | | | | MCP tool and HTTP |
| [`init_project`](#init_project) | | ✓ | | | | MCP tool and HTTP |
| [`generate_code`](#generate_code) | | | ✓ | | | MCP tool and HTTP |
| [`check_project`](#check_project) | | | ✓ | | | MCP tool and HTTP |
| [`update_dependencies`](#update_dependencies) | | | ✓ | | | MCP tool and HTTP |
| [`read_check_output`](#read_check_output) | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`preview_architecture`](#preview_architecture) | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`diff`](#diff) | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`start_build`](#start_build) | ✓ | | | | | HTTP |
| [`drop_build`](#drop_build) | ✓ | | | | | HTTP |
| [`set_build_queue`](#set_build_queue) | ✓ | | | | | HTTP |
| [`set_build_paused`](#set_build_paused) | ✓ | | | | | HTTP |
| [`get_build`](#get_build) | ✓ | ✓ | ✓ | ✓ | | MCP tool and HTTP |
| [`get_test_findings`](#get_test_findings) | ✓ | | | | | HTTP |
| [`list_builder_assignments`](#list_builder_assignments-and-get_builder_assignment) | | | ✓ | | | MCP tool and HTTP |
| [`wait_for_builder_assignment`](#list_builder_assignments-and-get_builder_assignment) | | | ✓ | | | MCP tool and HTTP |
| [`get_builder_assignment`](#list_builder_assignments-and-get_builder_assignment) | | | ✓ | | | MCP tool and HTTP |
| [`list_test_writer_assignments`](#list_test_writer_assignments-and-get_test_writer_assignment) | | | | ✓ | | MCP tool and HTTP |
| [`wait_for_test_writer_assignment`](#list_test_writer_assignments-and-get_test_writer_assignment) | | | | ✓ | | MCP tool and HTTP |
| [`get_test_writer_assignment`](#list_test_writer_assignments-and-get_test_writer_assignment) | | | | ✓ | | MCP tool and HTTP |
| [`report_tests_finished`](#report_tests_finished) | | | | ✓ | | MCP tool and HTTP |
| [`start_live_target`](#start_live_target) | | | ✓ | | | MCP tool and HTTP |
| [`stop_live_target`](#stop_live_target) | ✓ | | ✓ | | | MCP tool and HTTP |
| [`get_live_target`](#get_live_target) | ✓ | | ✓ | | | MCP tool and HTTP |
| [`draft_override`](#draft_override) | | | ✓ | | | MCP tool and HTTP |
| [`configure_model`](#configure_model) | ✓ | | | | | MCP tool and HTTP |
| [`get_model_connection`](#get_model_connection) | ✓ | | | | | HTTP |
| [`hand_over_model_settings`](#hand_over_model_settings) | | | | | ✓ | HTTP |
| [`verify_change`](#verify_change) | | | ✓ | | | MCP tool and HTTP |
| [`get_verification`](#get_verification) | ✓ | ✓ | ✓ | ✓ | | MCP tool and HTTP |
| [`review_verification`](#review_verification) | ✓ | | | | | MCP tool and HTTP |
| [`list_verifications`](#list_verifications) | ✓ | ✓ | ✓ | ✓ | | MCP tool and HTTP |
| [`approve_merge`](#approve_merge) | ✓ | | | | | MCP tool and HTTP |
| [`merge_change`](#merge_change) | ✓ | | | | | HTTP |
| [`approve_and_merge`](#approve_and_merge) | ✓ | | | | | HTTP |
| [`list_traces`](#list_traces) | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`get_team`](#get_team) | ✓ | | | | | HTTP |
| [`get_team_conversation`](#get_team_conversation) | ✓ | | | | | HTTP |
| [`send_team_message`](#send_team_message) | ✓ | | | | | HTTP |
| [`restart_team_role`](#role-controls) | ✓ | | | | | HTTP |
| [`create_terminal_ticket`](#terminal-stream) | ✓ | | | | | HTTP |
| [`attach_role_terminal`](#terminal-stream) | ✓ | | | | | WebSocket |
| [`start_team_agents`](#start_team_agents) | ✓ | | | | | HTTP |
| [`list_team_agent_options`](#list_team_agent_options) | ✓ | | | | | HTTP |
| [`dismiss_team_notice`](#dismiss_team_notice) | ✓ | | | | | HTTP |
| `identity` (`GET /project/identity`) | | | | | ✓ | HTTP |
| [`ensure_team`](#ensure_team-management) (`POST /project/team`) | | | | | ✓ | HTTP |
| [`attach_guide`](#attach_guide) (`POST /project/attach-guide`) | | | | | ✓ | HTTP |
| [`status`](#project-management-status) (`GET /project/status`) | | | | | ✓ | HTTP |
| `stop` (`POST /project/stop`) | | | | | ✓ | HTTP |
| `browser_link` (`POST /project/browser-link`) | | | | | ✓ | HTTP |

The user's browser session sends HTTP only, so the user-only MCP tools
(`confirm_intent`, `decline_revision`, `configure_model`, `review_verification`,
`approve_merge`)
appear in no agent's tool list. `highbay` and `highbay stop` call the management
operations. The views page exchanges its single-use link with
`POST /project/browser-session`. The response contains `session` and
`project_name`. The browser stores the session in origin-scoped local
storage and sends `Authorization: Bearer <session>`. On reload or when a
second tab opens, `GET /project/browser-session` validates that credential
and returns the session and project name. An invalid credential returns
`401`. Coding agents authenticate with their own role's bearer credential.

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
views page call. The management operations answer the same statuses with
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
views page can display live progress on the welcome card, and the read skips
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

The views page's waiting read. It answers as soon as the change list's
`version` differs from `since`, or after a few seconds with the same version.
It is traced but never saved in the diagnostics history.

#### `get_change`

`GET /changes/{change_id}`. **Output:** `ChangeCardResult`.

Reads one Change Card and changes nothing. The card's fields describe the
agreed revision, or the only revision while none is confirmed; `answers`
holds the user's answers to its questions. A proposed revision waiting beside
an agreed change is returned in `proposed_revision` with its `prompt`,
`summary`, `ambiguities`, `examples`, `preserved_behaviors`, `stories`,
`request_revision`, and `changed_design_files` (the
`design/*.go` files that differ from the ones the agreed revision was made
from). The server checks each saved revision's digest when it reads the file.
`not_found` (`404`) means no card has this `change_id`.

The change's latest revision, the proposed revision when one waits and
otherwise the card, also reports the answers the user has chosen on it and not
yet confirmed, each keyed by question `id`. They are recorded by
[`send_team_message`](#send_team_message) with a `revise_answers` context and
are never part of `request_revision`.

| Field | The answers it holds |
| --- | --- |
| `draft_answers` | Answers the revision already implements: one of the question's `options`, and its `draft_option` when it names one. `confirm_intent` accepts each as it stands. On an agreed revision an answer here can equal the confirmed one, after the user took back a change they had asked for. |
| `pending_answers` | Answers the user is waiting for the guide to implement: the user's own text, or an option other than the question's `draft_option`. They move to `draft_answers` on the revision that implements them. |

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
current approval; or remove the promotion settings with highbay promotion
remove and restart Highbay; or press Approve this result on a newly verified
run." The read records why on its `controlplane.check_approval` span: the
event `approval.hidden_tests_changed` when the tests changed, and the error
when the release binaries cannot be read.

#### `propose_change`

`POST /changes/propose`. **Input:** `change_id`, `prompt`,
`story_refresh_op_id?`, `analysis`. **Output:** `ChangeCardResult`.

Saves the guide's analysis of a request as a Change Card waiting for the
user. Highbay runs no model to propose or revise, so these operations need no
model key. The guide reads [`highbay://golden-path`](#mcp-resources), drafts only
in the `.highbay-draft` folder [`refresh_story`](#refresh_story) returns, and
sends `analysis`:

| Field | Content |
| --- | --- |
| `summary` | The change in plain words. |
| `ambiguities` | The questions only the user can answer, each a one-sentence `question` with at least two distinct one-line `options`, an optional `explanation` of what the decision controls and its tradeoffs (at most 600 characters, shown when the user asks for more), and an optional `draft_option` (the exact string in `options` that the evaluated draft design, Story, examples and preserved behaviors already implement when the choice changes them; omitted when every option fits the current draft); empty when nothing is open. |
| `examples` | Concrete examples (`scenario`, `input_summary`, `expected_outcome`, and `verification_kind`: `deterministic` or `model_judged`). Pre-Studio cards require at least one card-level example; Studio 4-layer cards (backed by a `design/stories` evaluation) may pass an empty list (`[]`) when acceptance examples live on Story flows (`required_tests[].example_ids`). `verification_kind` is a saved label for people and the test writer. Verification runs the scenarios of the selected suite, the tests Highbay accepted for the build or, with stored [verification settings](#highbay-verification-and-highbay-promotion), the operator's evaluator; the label does not select how or whether one runs. |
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
and a proposed revision return the note as `revision_note`, and the views page
shows it as **Revision note**; confirming or adopting the revision keeps it. A
card made by `propose_change`, and a revision saved before notes were recorded,
has none. The note is saved with the revision but is not part of its
`request_revision`, which covers `prompt` and the rest of the card's content:
a revision that repeats an earlier one's content keeps that `request_revision`
and records the newer note.

Saves the next revision of a change. `request_revision` names the latest
revision the guide read: the waiting proposed revision's, when one waits,
otherwise the card's. It is checked when the call starts and again before the
save.

| The change is | The revision |
| --- | --- |
| `needs_confirmation` | Replaces it. |
| `confirmed` | Is saved as the proposed revision beside the agreed one, replacing any earlier proposed revision. The agreed revision stays in force with its answers, approval, Story and design source, and previews, builds, verification and approval keep working on it until the user adopts or declines the proposed revision. |

The guide keeps or edits each current example by naming it in `prior_id`,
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

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | `request_revision` is not the latest revision, including the agreed revision while a proposed revision waits. |
| `drafted_before_drop` (`409`) | The user dropped a build after `story_refresh_op_id` was evaluated; call `refresh_story` to remake and evaluate the draft from the project folder, then revise again. |
| `unprocessable` (`422`) | Blank text, including a blank `prompt` or `revision_note`, an example not accounted for exactly once, an answer in `pending_answers` the revision drops or does not implement, a kept question that no longer accepts its answer in `draft_answers`, `story_refresh_op_id` does not name the owner's current succeeded `refresh_story` operation, or the project folder holds a `go.mod` and `story_refresh_op_id` is omitted when the revision being revised has no design. |

#### `confirm_intent`

`POST /changes/confirm`. **Input:** `change_id`, `request_revision`,
`answers`, `examples`. **Output:** `ChangeCardResult`.

The user's **Agree**, **Save agreement**, and **Use the new plan** actions on
the views page. It
confirms a waiting card, refines an agreed card, or adopts the proposed
revision named by `request_revision`. `answers` maps every open question's
`id` to exactly one of its `options`, character for character. `examples`
requires at least one entry on pre-Studio cards and may be `[]` on Studio
4-layer cards whose examples live on Story flows. Adopting makes
the proposed revision the agreed one, records the user in `confirmed_by`, and
carries over no approval. Changed answers or examples give the card another
`request_revision` and clear its approval; a submission that changes nothing
keeps both and returns the approval as [`get_change`](#get_change) does. When an
ambiguity declares `draft_option`, confirming an option that differs from
`draft_option` is refused with `unprocessable`: that choice requires the guide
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

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | A stale `request_revision`, or refining the agreed revision while a proposed revision waits (the message names **Adopt** and **Decline**). |
| `unprocessable` (`422`) | One message naming every missing answer, every answer that is not an option or differs from `draft_option`, and every unknown question `id`. |

#### `decline_revision`

`POST /changes/decline`. **Input:** `change_id`, `request_revision` (the
proposed revision's, 64 lowercase hex characters). **Output:**
`ChangeCardResult`.

The user's **Decline**. The proposed revision is removed; the agreed revision
stays exactly as saved.

| Refusal | When |
| --- | --- |
| `400` | `change_id` is empty or `request_revision` is malformed. |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | No proposed revision waits, or `request_revision` is not the waiting one. |

### The Story

#### `refresh_story`

`POST /workspace/story/refresh`. **Input:** none. **Output:**
`StoryRefreshResult` (`op_id`, `state`, `snapshot_digest`, `draft_folder`,
`stories`, `diagnostic`, `message`).

Reads the guide's draft Go module in `.highbay-draft` (`go.mod`, `go.sum` and
the non-test `.go` files under `design/`; on the first `refresh_story` after
the user drops a build with [`drop_build`](#drop_build), Highbay remakes
`.highbay-draft` from the project folder and notes in `message` that edits made
before the drop are gone until a revision is saved),
computes its `snapshot_digest`, and starts, or reuses, an evaluation
of its Stories. It answers at once with `state` `running` or `succeeded`.
There is one current evaluation per project, kept in memory only: refreshing
unchanged files returns it, and refreshing changed files, or after a failure,
replaces it. An evaluation has 5 minutes and survives the caller
disconnecting. A design that does not use the Story language succeeds with
`stories: []`.

| Refusal | When |
| --- | --- |
| `unprocessable` (`422`) | The project folder has no `go.mod` or was replaced; a draft file is not valid UTF-8, cannot be parsed as Go, or imports a package of the project outside `design/` (the message names the file and line); or `.highbay-draft` is a link or a file, not a folder. |
| `unavailable` (`503`) | The server is stopping. |

#### `get_story_refresh`

`GET /workspace/story/refresh`. **Output:** `StoryRefreshResult`.

Reads the current evaluation without starting one. `state` is `none` (none
since the server started; call `refresh_story`), `running`, `succeeded` with
`stories` (each Story's `name`, `description`, `actors` and `flows`, with
`complete`, `steps` and open `questions`), or `failed` with a `diagnostic`.
Pass a succeeded `op_id` as `story_refresh_op_id` to
[`propose_change`](#propose_change) or [`revise_change`](#revise_change).

When a design file imports the Story language but the draft's `go.mod`
does not require `github.com/goadesign/highbay/story`, the `diagnostic` of the
failed evaluation also names the step: “`In the folder that holds that
go.mod, run: go get github.com/goadesign/highbay/story@<version>, then try
again.`” The version is the one Highbay's own `go.mod` requires. The guide runs
the command in its draft, whose `go.mod` was evaluated. A project made by
`highbay init` or `init_project` already requires the module.

#### `update_draft`

`POST /workspace/draft/update`. **Input:** none. **Output:**
`DraftUpdateResult` (`draft_folder`, `taken`, `merged`, `to_correct`).

The guide brings design changes from the project folder into `.highbay-draft`
(making `.highbay-draft` first when missing, as [`refresh_story`](#refresh_story)
does) without running an evaluation. Call it before drafting each new change,
such as after the user merges a passed build, and whenever a design file
changed in the project folder outside Highbay (after committing an outside design
change when a build or verification reports `design_changed_outside`).

For each Go file under `design/` (test files excluded) in the recorded history,
`.highbay-draft` or the project folder, Highbay compares the project folder's
canonical Go version and the draft's version over a comparison base: whichever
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
  changed the file and `git merge-file` merges them without conflict into valid
  Go, Highbay writes the canonical Go result into `.highbay-draft` and lists its
  path in `merged`.
- When a file needs correction, it is listed in `to_correct`
  (`path`, `folder`, `problem`), in path order. `path` is relative to the folder
  that `folder` names: `draft_folder` for the guide's draft, or `project_folder`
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

The guide fixes entries whose `folder` is `draft_folder` inside the result's
`draft_folder`. For an entry whose `folder` is `project_folder`, it tells the
user what to correct there and waits; it never edits the project folder. It
calls `update_draft` again until `to_correct` is empty, then calls
[`refresh_story`](#refresh_story).

| Refusal | When |
| --- | --- |
| `unprocessable` (`422`) | The project folder was replaced; `.highbay-draft` is a link or a file rather than a folder, its `.gitignore` has no Highbay draft marker, or its provenance is missing; the draft or provenance changed while Highbay first made the draft; the draft's or project folder's `go.mod` is missing, or a `go.mod`, `go.sum` or design file there is not regular, cannot be read or is not valid UTF-8; or a design file in the project's current commit cannot be parsed as Go or is a link or submodule. The message names the file or folder and who corrects it. The guide corrects its draft, or asks the user to correct the project file (and commit a correction to committed design), then calls again. |
| `conflict` (`409`) | The project's commit, the draft, the project files or the design provenance changed while preparing the update (`The project's commit changed while preparing the draft update; call update_draft again.` or `The draft, project files or design provenance changed while preparing the update; call update_draft again.`). |
| `unavailable` (`503`) | The server is stopping. |

### Project files and checks

#### `open_views`

`POST /views/open` or MCP tool `open_views`. Takes no fields. The guide or
user asks the project server to open a fresh views session. The server
mints a short-lived, single-use link and gives it directly to the local
browser opener. The result contains `opened`, `message`, `team`, `channel`,
and `handle`. The guide uses the returned team, channel, and handle to join
Chorus. The link and session credential stay with the server and browser.

#### `init_project`

`POST /workspace/init`. **Input:** `module_path?`, `dir?`,
`worked_example?`. **Output:**
`InitProjectResult` (`dir`, `module_path`, `service_name`, `commit`).

Creates the [`highbay init`](#highbay-init) starter, blank unless
`worked_example` is `true`, and runs `go mod tidy`,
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
unrelated symlinks; it refuses existing Go/Highbay project markers (`go.mod`,
`go.sum`, `go.work`, `go.work.sum`, `*.go`, `.git`, `.gitignore`, `.highbay*`,
`cmd`, `design`, `eval`, `gen`, `internal`, `AGENTS_QUICKSTART.md`) or collisions
with generated starter paths. It publishes the checked starter with `.git` last
and resumes interrupted publication on restart.

| Refusal | When |
| --- | --- |
| `unprocessable` (`422`) | `module_path` or `dir` is invalid. |
| `conflict` (`409`) | The workspace already holds a project or durable work based on it, the child destination exists, or the in-place destination contains an entry the operation cannot preserve. |
| `not_implemented` (`501`) | The `highbay` binary was built without an exact module version. Install a tagged or pseudo-versioned release, stop the running project server with `highbay stop` in the project folder (it keeps the version it started with, and a new `highbay` refuses to attach to an older server), restart the coding agent so its `highbay stdio` is the new build, then call `init_project` again. |

#### `generate_code`

`POST /workspace/generate`. **Input:** `target?` (`candidate`, the default, or
`eval`). **Output:** `GenerateCodeResult` (`target`, `files_written`,
`warnings`).

The builder's generation in its `.highbay-build` working copy on `highbay/build-<n>`
(never in the project folder). For `candidate` (the default), it writes the open
build's saved agreed design into `design/` of the builder's working folder,
checks that `go.mod` there requires the modules that design imports, compiles
the design, and replaces that module's `gen/` exactly as [`highbay gen`](#highbay-gen)
does. With `{"target":"eval"}`, it regenerates the `eval/` module of the
builder's working folder from that module's own design. In a build that runs
with a test writer (without stored verification settings), `eval/`,
`eval/design/` included, belongs to the test writer and the builder leaves it
untouched; Highbay regenerates `eval/gen/` in `.highbay-tests` when
`get_test_writer_assignment` marks an assigned build's assignment read and on
each report. Both targets require an open, undropped build in force with the
builder's assignment read. It compiles only; call
[`check_project`](#check_project) to build and test before committing. An error
means `gen/` was not replaced; a warning means it was.

| Refusal | When |
| --- | --- |
| `no_build` (`409`) | No build is open, or the open build was dropped. |
| `conflict` (`409`) | The open build is of an earlier revision (`in_force: false`); the user builds the agreed revision first. |
| `assignment_unread` (`409`) | The builder has not read the open build's assignment; call `get_builder_assignment` first. |
| `copy_off_branch` (`409`) | `.highbay-build` is not on `highbay/build-<n>` or has a Git operation in progress. |
| `working_folder_missing` (`409`) | The builder's working folder in `.highbay-build` is missing or not a directory. |
| `working_copy_busy` (`409`) | Another operation is using the builder's working copy; call again when it ends. |
| `missing_modules` (`422`) | `.highbay-build/go.mod` lacks a module the agreed design requires, requires an older version, or has a differing `replace` directive. |
| `unprocessable` (`422`) | The module is absent, replaced or invalid. |
| A server fault (`500`) | The design does not compile or generation fails; the message states the failed phase and says to call `generate_code` again. |

#### `check_project`

`POST /workspace/check`. **Input:** none. **Output:** `CheckProjectResult`
(`op_id`, `passed`, `message`).

Runs `go test ./...` in every Go module of the builder's working folder in
`.highbay-build` on `highbay/build-<n>` (skipping
`testdata`, `vendor` and folders starting with `.` or `_`, and leaving out
`eval` without stored verification settings when the project has the starter
test layout `go.mod` and `eval/go.mod`: `Left test module eval out (tests
belong to the test writer)`) on the current files in `.highbay-build`, uncommitted
edits included, without changing them. The server copies
the files (leaving out `.git` and `.highbay*`, never following a link) into a
private folder, then runs each module in two Linux containers from
`golang:1.27.3`: first preparing dependencies with your `GOPROXY`,
`GOSUMDB`, `GOPRIVATE`, `GONOPROXY`, `GONOSUMDB` and `GOINSECURE` and no
credentials, then testing with no network. Dependency preparation omits package
names so they cannot displace Go's errors from the failure message. A helper process, `highbay
check-run`, owns the containers and finishes removing them even when the call
is canceled or the server stops. `passed` is true only when every module's
tests pass. `message` (at most 16 KiB) names the first failure; read the full
output with [`read_check_output`](#read_check_output). When the message says
`go.sum` or `go.work.sum` needs entries or `go.mod` needs an update, call
[`update_dependencies`](#update_dependencies).

The project retains downloaded modules and toolchains in its private
`check-modcache/` directory across checks, dependency updates and server
restarts. Only dependency preparation and tidy may write this cache. Test
containers mount it read-only, with `GOPROXY=off` and no network; their compiler
cache, home and temporary files stay private to each command. Every call still
loads the current module/workspace manifests and runs the tests. Cached downloads
do not supply missing or replace incorrect `go.sum` or `go.work.sum` entries.
Go checks recorded download identity; reuse does not rehash extracted cached
files or authenticate changes made by other same-user host programs. Operation
cleanup never removes the retained directory. Projects keep separate caches.

| Refusal | When |
| --- | --- |
| `no_build` (`409`), `assignment_unread` (`409`), `copy_off_branch` (`409`), `working_folder_missing` (`409`), `working_copy_busy` (`409`) | As for `generate_code`. |
| `unprocessable` (`422`) | The builder's working folder has no Go module. |
| `unavailable` (`503`) | `docker` is missing, the engine does not answer or is not local, or the image cannot be pulled. Start Docker and call again: the server looks Docker up on every call. An engine other than the default needs `DOCKER_HOST` or the Docker context in the server's environment. |
| An error naming a path or a container | The files changed while they were copied, or a container's removal could not be confirmed (`docker rm -f <name>`). The server checks again at every stop and start. |

#### `update_dependencies`

`POST /workspace/dependencies`. **Input:** none. **Output:**
`UpdateDependenciesResult` (`op_id`, `files_written`, `message`).

Runs `go mod tidy` for every module of the builder's working folder in
`.highbay-build` on `highbay/build-<n>` in the same kind of private copy and
containers, with network, then writes back into `.highbay-build` only the `go.mod`,
`go.sum` and `go.work.sum` files whose bytes changed. Without stored verification
settings, when the project has the starter test layout (`go.mod` and `eval/go.mod`
for `<module>/eval`), `eval` is left out (`Left test module eval out (tests belong
to the test writer)`). A file that is a symlink, or that
someone edited during the call, is not written, and `message` says why.
Modules and files are written one at a time, so a stopped call can leave a
module with its updated `go.mod` and its earlier `go.sum`; `message` lists
each file written and not written. Refusals are those of `check_project`.

For a Studio service slice, Highbay resolves the root requirements and
checksums using the Builder's service files. It checks the proposed changes
against the agreed design and commits them to a new shared base for all
slices. A clean working copy moves to the new base and reports its changed
manifests in `files_written`. A working copy with uncommitted edits keeps
its files. Commit the intended service changes, set other edits aside,
and call `check_project` or `get_builder_assignment` to move it to the new base.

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
the guide proposed or revised with evaluated: the C4 `containers` and
`edges`, `agent_policies`, and `tools` with their `input_binding`. It reads
and evaluates no file. It reports what the design declares; it does not
compare it with the change. A tool's `requires_confirmation` shows a design
declares a confirmation gate, not that the application delivers it; see
[`examples/orders`](../examples/orders/README.md) for an implemented one.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | `request_revision` names neither the revision in force nor the proposed revision, for example a proposal another proposal replaced. |
| `unprocessable` (`422`) | The revision holds no saved architecture (the guide calls `refresh_story`, then `revise_change` with its `op_id`), the design declares no Goa API or service container, or an agent declares no positive `TimeBudget` and `DefaultCaps(MaxToolCalls)`. |

#### `diff`

`POST /diff`. **Input:** `old` and `new` (`DesignSnapshot`). **Output:**
`DiffResult`. Compares two design snapshots as [`highbay diff`](#highbay-diff)
does.

### Live target and model connection

A live target is the one running copy of the application the server builds
from a commit, so the builder can try prompt wording with
[`draft_override`](#draft_override). Its program follows the
[live target prompt contract](#live-target-prompt-contract).

#### `start_live_target`

`POST /live-target`. **Input:** `change_id`, `candidate_commit` (a full commit ID).
**Output:** `LiveTargetResult` (`candidate_commit`, `url`, `message`).

Checks the owner's confirmed change and builds the candidate as verification
does. Without stored verification settings, the current revision must have a
build whose tests Highbay accepted, and a model must be chosen in the Live target
view. The candidate's programs come from `candidate_commit`; the generated test
program comes from the accepted tests commit and starts them with `--live`.
Builder edits to its own test module never become that live test program.
With stored verification settings, the named evaluator starts the target and
needs no build or accepted tests; the change must still be owned and confirmed.
`url` is the application's loopback address.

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
| `not_found` (`404`), `forbidden` (`403`) | The change does not exist or belongs to another owner. Take `change_id` from the builder's assignments. |
| `conflict` (`409`) | The change is not confirmed, the commit is not in the repository, or the project folder was replaced. Without stored verification settings, a candidate that changes hand-written files of the test module or shares no history with the accepted tests is also refused. Follow the named user or builder step; after restoring and committing the test module, retry the intended verification or live-target start. |
| `no_build` (`409`), `tests_not_accepted` (`409`) | Without stored settings, the current revision has no build or its tests are not accepted. The message names who acts; the builder waits for that step before verifying or starting again. |
| `no_test_layout` (`409`) | The required starter test layout is missing; follow the same layout step as verification. |
| `live_target_failed` (`422`) | Building or starting failed. For written tests, fix the candidate's startup or tell the user so the test writer can correct and report its acceptance package. If the earlier target's processes could not be confirmed stopped, stop and start Highbay before another start. |
| `live_target_unavailable` (`501`) | The server is stopping, or a written-tests project has no model choice. The message names whether to start Highbay again or choose a model in the Live target view. |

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
(`candidate_commit`, `url`, `started_at`, and `prompts`: each accepted
draft's `prompt_id`, `version` and `accepted_at`, never its text);
`ended` (`candidate_commit`, `started_at`, `ended_at`, `message`); or
`not_confirmed_stopped` (`candidate_commit` and a `message` naming the step:
stop and start Highbay). An unexpected ending is published only after confirmed
process cleanup. Its message states that the exact cause is unavailable and
names the builder's recovery step; it exposes no address, key, provider
settings, prompt drafts or logs. That one observation survives reads and page
reloads until a successful explicit Stop, an accepted replacement, or the
server's restart. It is not durable history. A read changes and saves nothing.

#### `draft_override`

`POST /sandbox/draft`. **Input:** `target_kind` (`prompt_template` or
`compiled_rule`), `prompt_id?`, `new_content`. **Output:**
`DraftOverrideResult`.

Sends prompt text to the running live target. An accepted `prompt_template`
draft answers `applied_in_store: true` with the `prompt_version` the target
returned. A `compiled_rule` change is never applied and needs no target: it
answers `applied_in_store: false` and `requires_rebuild: true`, with a
`message` saying that the rule needs a Go rebuild and verification.

| Refusal | When |
| --- | --- |
| `no_live_target` (`409`) | No live target runs; call `start_live_target` first. Nothing changed. |
| `prompt_not_found` (`404`), `invalid_prompt` (`422`) | The target refused the text; its prompt is unchanged. |
| `target_rejected_credential` (`502`) | The target refused the server's key; start it again. |
| `live_target_ended` (`409`) | The target ended unexpectedly before this call, or stopped during the update. The former changes nothing and names the builder's recovery step; during an update it may or may not have applied the text. |
| `update_not_confirmed` (`502`) | The target did not answer, so it may or may not have applied the text; send it again. |

#### `configure_model`

`POST /cp1/model`. **Input:** `provider` (`anthropic` or `openai`) with
`model_name`, or `gateway_addr` alone. **Output:** `ModelConfigResult`.

The user's **Apply** in the Live target view. It chooses, without a restart,
the model that live targets started afterwards receive: a direct provider,
whose request settings the guide's `highbay stdio` connection or bare `highbay`
handed to the server from its environment
([`hand_over_model_settings`](#hand_over_model_settings)), or a plaintext
gRPC `goa-ai` model gateway at a hostname or IP address and port 1–65535,
such as `127.0.0.1:53114` or `[::1]:53114`, without a URL scheme or path.
Highbay validates its syntax without trying to connect. A running target keeps its model. Keys never
travel in this request or through MCP. The choice and the held settings last
until the server stops; after a restart no model is chosen, so the next
guide attachment or bare `highbay` hand-over selects that provider's default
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
held provider's settings, as held when it is accepted. The test writer's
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

Both policies keep the full checkout, including sibling files used by local
module replacements.

#### `verify_change`

`POST /changes/{change_id}/verifications`. **Input:** `change_id`,
`request_revision`, `candidate_commit`. **Output:**
`VerificationStatusResult`.

The builder asks the server to verify its commit for the agreed revision. The
server accepts the run into a run directory and answers at once with
`state.type == "running"`. A separate supervised process carries the run out
and outlives the call and server restarts; read it with
[`get_verification`](#get_verification).

Which tests run depends on the project:

| The project has | Tests that run |
| --- | --- |
| No stored verification settings | The tests Highbay accepted for the user's build of this revision, at their tests commit (`get_build` shows `tests.state == "accepted"`). The run builds the application's programs from `candidate_commit` and the test program `eval/gen/cmd/<service>-evals` from the tests commit, both read from Git, never from working files. Both commits need the layout `highbay init` makes: `go.mod`, `eval/go.mod` for `<module>/eval`, `cmd/<service>` in the candidate and the generated test program in the tests commit. |
| Stored verification settings | The evaluator the settings name, at their `suite_commit`. The change's open, undropped build of the agreed revision is still required for the builder's working copy and branch. |

Tests a separate agent wrote run, like the application, as ordinary processes
with your file and network access. Their program starts with
only `PATH` and `TMPDIR` (a folder inside the run directory): no model key
and no other variable of the server. An evaluator named in stored
verification settings runs with the server's environment, plus every held
provider's settings.

| Refusal (all `409`) | When and the step |
| --- | --- |
| `no_build` | No build is open, the open build belongs to another change or is of another revision (named), the user dropped the build, or the build was started without a test writer while verification settings were stored and they have since been removed. The user builds again. |
| `assignment_unread` | The builder has not read the open build's assignment; call `get_builder_assignment` first. |
| `copy_off_branch` | `.highbay-build` is not on `highbay/build-<n>` or has a Git operation in progress. |
| `working_folder_missing` | The builder's working folder in `.highbay-build` is missing or not a directory. |
| `build_branch_mismatch` | `candidate_commit` is not on the open build's branch `highbay/build-<n>`, does not descend from the build's base commit, is the base commit itself, or holds commits from another build's branch. |
| `design_changed_outside` | A design file at `candidate_commit`'s merge base with the project's commit was changed outside Highbay. |
| `tests_not_accepted` | Highbay has not accepted the build's tests. The message names their state (assigned, reported, needs changes, could not run) and who acts next, and ends with the builder's own step, for example `the tests of this build are not accepted; their state is reported: Highbay is checking the test writer's report; your step: call wait_for_builder_assignment until the tests are accepted; then read get_builder_assignment and verify or call start_live_target again`. |
| `no_test_layout` | A commit lacks the layout, naming what is missing: the builder fixes its commit, or the test writer reports again for the tests commit. Also an accepted tests commit the repository does not hold (the test writer reports again, or the user builds again), and a project folder in no Git repository (make it one and commit). |
| `conflict` | The card is not confirmed or `request_revision` is stale; Highbay is using the builder's working copy (call `verify_change` again when that operation has ended); `candidate_commit` is not in the repository (commit it and try again), shares no history with the project's current commit, or its `design/` differs from the open build's agreed design (run `generate_code` to restore the agreed design, commit on `highbay/build-<n>`, and verify again); without stored verification settings, `candidate_commit` changes hand-written files of the test module since the last commit it shares with the accepted tests commit (`eval/gen/...` and `eval/AGENTS_QUICKSTART.md` excluded; the message names up to 20 files, notes on `eval/go.mod` changes that renaming the service module is the user's to do on their own branch between changes, and gives the `git restore` or `git rm -f` command to restore or remove them and commit again) or shares no commit with the accepted tests commit (build the change again from the project's current commit, then read the new assignments and verify again); or the project folder was replaced after the server started (stop and start Highbay). |

`not_found` (`404`) means no card has this `change_id`.

#### `get_verification`

`GET /verifications/{run_id}`. **Output:** `VerificationStatusResult`.

Reads one run, whatever happened to the card since. It returns
`change_id`, `request_revision`, `candidate_commit`, `suite_commit`,
`accepted_at`, `test_source`, `inputs_current`, and `state`. The state's
`type` names the outcome and its `value` holds these fields:

| `state.type` | Fields of `state.value` |
| --- | --- |
| `running` | `started_at` |
| `completed` | `suite_id`, `environment` and the builder view of the `report`, in which hidden scenarios appear only as `holdout-N` |
| `not_completed` | `kind` (`execution_failed` or `interrupted`), `stage` (`checkout`, `build`, `describe`, `suite`, `report` or `supervise`) and a `summary`; the full output stays in the run directory's `executor.log` |

`test_source`, recorded when the run started, is `evaluator`, or
`written_tests` with the tests' `commit` and the `notice` `These tests were
written by a separate agent on this machine and are not isolated from the
builder.` The test writer may read only the runs of a change it has an
assignment for; any other run is refused as `forbidden` (`403`). `not_found`
(`404`) means no such run.

For a completed run, get and list responses also include optional
`candidate_binaries_dir` when the caller is the user and the server has
promotion settings. It names the actual folder of binaries built by that
run, read from its recorded plan, rather than a reconstructed run layout.
Agents never receive this path. The Verify view shows it under **Binaries
built by this run**, as selectable code, and repeats it in the approval
error panel for that selected run.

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
The test writer may list only the runs of a change it has an assignment for;
any other change is refused as `forbidden` (`403`). `not_found` (`404`) means
no card has this `change_id`.

#### `approve_merge`

`POST /changes/approve`. **Input:** `change_id`, `request_revision`,
`candidate_commit`, `report_digest`. **Output:** `ChangeCardResult` with
`approval`.

The user's **Approve this result** for a passed run. The server takes the
tests commit from the plan for that revision: the commit Highbay accepted for
the build, or the `suite_commit` of the stored verification settings. It
loads the full report from the project's report store, derives it again from
its evidence, and checks that it passed and ran those tests against
`candidate_commit` for `request_revision`. When promotion settings are
stored, it also measures the release binaries in
`<release_dir>/<candidate_commit>/`; without them, the approval records no
release binaries. Then it saves the approval, after checking that the
revision and its accepted tests did not change meanwhile. The approval names
two commits: `candidate_commit`, the builder's commit on `highbay/build-<n>`,
and `suite_commit`, the tests commit on `highbay/tests-<n>` (or the stored
evaluator's commit), with `test_source`. Approval records permission to
merge; it changes no branch. The page offers **Merge into current branch**
for the current approved result and keeps manual instructions as a secondary path. See
[`merge_change`](#merge_change) for the separate user operation.

| Refusal | When and the step |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | The card is not confirmed, `request_revision` is stale, or the accepted tests changed while approving (approve again). |
| `no_build` (`409`) | The change has no open, undropped build of the agreed revision, or a builder-only build lost stored verification settings; the user builds again. |
| `build_branch_mismatch` (`409`) | `candidate_commit` is not on the open build's branch `highbay/build-<n>`, does not descend from the build's base commit, is the base commit itself, or holds commits from another build's branch. |
| `tests_not_accepted` (`409`) | Highbay has not accepted the build's tests. The message, which the user reads, names their state and who acts next, naming the builder rather than instructing it, for example `the tests of this build are not accepted; their state is reported: Highbay is checking the test writer's report; the builder verifies again after its verdict`. |
| `unprocessable` (`422`) | The report did not pass, does not follow from its own evidence, was made for another candidate commit or another revision than the ones named, or ran tests at another commit than the tests chosen for the revision. For other tests the message names both commits and ends with the step `the builder verifies the candidate again; then approve that run`. |
| `unprocessable` (`422`) | Promotion settings are stored and a release binary is missing, unreadable or differs from the run's. The message names no folder path and ends with the step `publish the binaries the run built, whose folder the run's Proof view shows, into the release folder that the promotion settings name, in a folder named after the commit, or remove the promotion settings`: that folder is `<release_dir>/<candidate_commit>/`, and removing the settings is `highbay promotion remove`, then `highbay stop` and `highbay`. |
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
returns the branch and its current tip without merging again. Highbay stops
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

**Input:** the user's start button in Build, such as **Build this change**
for a first build.
**Who acts:** the server saves the agreed revision's Story and design, with
the answers, examples and preserved behaviors the user confirmed for it,
creates any missing `.highbay-build` and `.highbay-tests` working copies, gives the
builder and the test writer their assignments, and adds them to the team; when
each worker first reads its assignment, Highbay joins its working copy to the
build's branch, and `get_test_writer_assignment` writes the required tests when
marking the assignment read. **What the user sees:** the Build section shows the
build, each
role's assignment, the test writer's progress and the result of the worker
start request.

A project has one open build, numbered `n`, whose `taking.state` is `building`,
`passed`, `merged` or `dropped`. Building another change is refused with
`previous_change_open` until the open build is `merged` or `dropped`. Building
the open build's own change again before it is `merged` or `dropped` keeps its
number `n` and base commit (requiring `replaces` while `taking.state` is
`building`) and makes both assignments unread; building it again after a merge
starts a new numbered build from the project's current `HEAD` commit, and so
does a build after a drop once the revision to build was drafted after that
drop; a revision drafted before it is refused with `drafted_before_drop`. A
proposed revision is built only after the user adopts
it. With stored verification settings, a build adds only the builder.

**The build working copies.** Highbay creates linked Git working copies inside
the project folder at `.highbay-build` on `highbay/build-<n>` for the builder and,
when no verification settings are stored (the project then needs the test
layout `highbay init` makes), at `.highbay-tests` on `highbay/tests-<n>` for the
test writer, each starting at the build's base commit. It adds `# Highbay's
working copies.`,
`.highbay-build/` and `.highbay-tests/` to the repository's own `.git/info/exclude`
file, never to a tracked file, so `git status` stays clean. Starting a build
creates any missing working copy and leaves existing copies where they are;
when each worker first reads its assignment for a new numbered build, Highbay
switches its copy to `highbay/build-<n>` or `highbay/tests-<n>` at the build's base
commit (first committing any uncommitted files left on an earlier build branch
of that role onto that earlier branch with `Left uncommitted when change <id>
started`). Accepted tests are commits on `highbay/tests-<n>`, so deleting a
working copy loses only uncommitted work: the next build recreates the folder.

**Required tests.** For a build with a test writer, Highbay writes the test
module's Story table, `eval/design/story_tests.go`, which declares one scenario
per finished flow of the saved Story, and generates the module from its design.
Flow `production-rollback-requires-approval` requires scenario `production_rollback_requires_approval` and the hook
method `ProductionRollbackRequiresApproval`. Unfinished flows require none; with no finished flow,
the test program must still build. Highbay writes the table and the test module's
generated code when `get_test_writer_assignment` marks an assigned build's
assignment read (at report 0) and again at each report, generating with the
table it renders in place of whatever the test writer left at that path; the
test writer leaves that file as it is. Because the required tests are part of
the module's design, regenerating the module keeps them. A generation that
fails writes neither the table nor the generated code, so the copy stays as it
was; only a symbolic link at the table's path is replaced by the table first.
When that marking read cannot write them, a cause the test
writer can fix, such as a test module design that does not compile, sets the
tests to `needs_changes` with that finding, at report 0. Any other cause sets
`could_not_run`, with a reason that says what failed (the preparation's time
limit or a server stop, a download of the module's dependencies that fails
outside the test writer's changes, the generator and its phase, or writing
the generated folder into the copy; for any other cause, the reason points
at the server's trace) and the user's step, which ends with
building the change again.

**Limits and recovery.** A build start's saving and copy-making, and the
writing of the required tests on the test writer's read that marks its
assignment read, each have five minutes and continue if the page closes. One
operation at a time uses each working copy. A build start does not wait: it
answers `working_copy_busy` while another start, a worker's assignment read,
one of the builder's tools (`generate_code`, `check_project`,
`update_dependencies`, `verify_change`) or a check of a report is running. A
worker's assignment read and the builder's tools are refused too while their
copy is in use (`working_copy_busy`, or `conflict` for `verify_change`); only
Highbay's check of a report waits for the copy. After a start has saved the
build and made the copies,
bringing the team up has 45 seconds. A team problem after saving leaves the
build and its roles in place. Follow the recovery step, then choose **Start
workers**. If the server stops after saving, the saved build
stays; building again makes any missing working copy and registers the roles.
Required tests that a stopped read did not finish writing are written again at
the test writer's next report.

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
| `drafted_before_drop` | 409 | The agreed revision was made from a draft before a build was dropped; the guide refreshes the Story and revises the change, and the user adopts the revision before building. |
| `design_changed_outside` | 409 | A design file at the build's base commit is not a version the agreed revision was made from: it was changed outside Highbay. The message names the file and the commit. |
| `unprocessable` | 422 | Two finished flows would have the same test name, or one has an empty name; the guide revises the Story. |
| `not_repository` | 409 | Make the project folder a Git repository and commit its files. |
| `no_commit` | 409 | Commit the project's files. |
| `no_test_layout` | 409 | The project has neither stored verification settings nor the test layout; store verification settings, then build again. |
| `git_identity_missing` | 409 | Configure Git's name and address, then build again. |
| `copy_folder_in_use` | 409 | Move the project's `.highbay-build` or `.highbay-tests` entry, which is not Highbay's working copy, out of the project. |
| `tests_branch_in_use` | 409 | Another working copy holds `highbay/build-<n>` or `highbay/tests-<n>`; the message names it and the step. |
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
which is how the board's **Planning** column holds it. Reordering clears every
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

The user's **Drop change** confirmation on the views page. Marks the open build
`dropped` when its `change_id` and `started_at` match (the page offers the
action while `taking.state` is `building` or `passed`; a `merged` build may be
dropped too), records the branches (`highbay/build-<n>` and
`highbay/tests-<n>`) that already hold commits beyond the build's base in
`kept_branches`, stops that build's workers, refuses their tools with
`no_build`, and causes the next [`refresh_story`](#refresh_story) to remake
`.highbay-draft` from the project folder. The dropped build no longer blocks starting another build,
but an agreement drafted before the drop still cannot be built. The guide
refreshes the draft and revises the change, then the user adopts that revision;
[`get_build`](#get_build) reports this condition as `drafted_before_drop`. Other
start checks still apply.

| Refusal | HTTP | Recovery |
| --- | --- | --- |
| `not_found` | 404 | No card has this `change_id`, or the project has no open build. |
| `build_changed` | 409 | The open build (`OpenBuildRefusal`) belongs to another change or has a different `started_at` than named. |
| `conflict` | 409 | The build was already dropped. |

### Judging reports

Highbay, not the test writer, decides whether the tests count. Each
[`report_tests_finished`](#report_tests_finished) raises the build's report
number and wakes the server's report checker, which judges the working copy
against the build's saved Story:

1. It writes the required tests into the copy again from the Story. Like the
   test writer's read that marks its assignment read, it first removes any
   `.highbay-gen-*` staging folder that a
   write cut short by a server's death left in the test module. An entry with
   such a name that is a link, a file, or a folder holding anything but a
   generated `gen` folder is the test writer's and is left alone.
2. It checks that `.highbay-tests` is on `highbay/tests-<n>` with no Git operation
   in progress and that only files inside the test module changed since the
   build's base, regenerates the generated folder in a private snapshot,
   downloads the module's dependencies, builds the test program
   `./gen/cmd/<name>-evals` (10 minutes), and lists its
   scenarios (60 seconds). The build and the listing run as ordinary
   processes with your file and network access, each in its own process
   group that the check stops; a process that starts its own session leaves
   its group and keeps running. The whole judgment has 15 minutes. Before
   recording an acceptance, it also checks that the tip of `highbay/tests-<n>`
   descends from the build's base without commits from other builds' branches.
3. Its verdict replaces `reported` and marks the test writer's assignment
   unread:
   - `needs_changes`, with findings, such as a missing hook method, a file
     changed outside the test module, a scenario tagged `holdout`, a module
     that does not declare exactly one evaluation suite, or a build or
     listing that ran out of time (when building hits the 10-minute limit, the
     finding says `The test program did not finish building within 10 minutes. Report again: the retained build cache can reuse compilation that completed. If it still does not finish, make the test module build faster, for example with fewer or smaller dependencies.`);
   - `accepted`: Highbay commits the tests on `highbay/tests-<n>` and marks the
     builder's assignment unread too;
   - `could_not_run`: a cause the test writer cannot fix, with the user's
     step.

Highbay never shows the output of the dependency download, which may hold
proxy settings, so it decides whose failure a failed download is from what it
can compare. When the test module's `go.mod` and `go.sum` are those of the
copy's base, or the base's own cannot be downloaded either, the check could
not run, and the step has the user run the download in the terminal `highbay`
was started from, where its output can be read. When the base's lists
download and only the test writer's changed ones do not, it is the test
writer's finding, which names the base commit. A module the test writer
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
stays the same. To recover, the guide calls `refresh_story` and `revise_change`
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
| `required_tests` | Required for every caller: one `RequiredTest` per finished flow in the saved build Story, in declaration order (`story`, `flow_key`, `scenario`, `hook`); empty when none. Later agreement edits do not replace this list. It names requirements, not a mapping from findings to tests or proof of evaluator coverage. |
| `builder` | `read` (whether the builder read its assignment), plus optional `branch` (`highbay/build-<n>`), `head_commit` (in `get_build` while `taking` is `building`: the commit `highbay/build-<n>` points at once it differs from the build's base; omitted in other states—a passed build records its verified `candidate_commit` in `taking`), `last_check_passed` and `last_check_at` (outcome and completion time of the latest completed `check_project` for this build on the builder's working folder, committed or not; independent of `head_commit`). |
| `test_writer` | `read`, `report` (0 until the first report, one more with each) and `tests`. |

`required_tests` also appears in other responses carrying `StartedBuild`,
including build start and drop. Regenerate validating clients for this required
field and update the server and embedded page together. Existing saved builds
need no conversion; the server derives the list from their saved Story.

`taking.state` becomes `merged` when the project folder's checked-out branch
holds the commits of one passed run: the builder's commit and, for written
tests, the tests commit. Stored evaluator tests are never merged. Each commit
counts when it is in the branch's history or a squash commit holds every file
it changed as that commit has it. A merged build no longer blocks starting
another build; `start_build` still applies its other checks.

`tests.state` is `not_used` (stored verification settings), `assigned`,
`reported`, `needs_changes` (`finding_count`, never the text), `accepted`
(`commit`, `not_judged`) or `could_not_run` (`reason`, `step`); each verdict
carries `checked_at`. A build started with only the builder is usable while
verification settings are stored; once they are removed, it reads as
`not_started` and the user builds again.

### `get_test_findings`

`GET /changes/{change_id}/build/findings`. **Output:** `TestFindings`
(`change_id`, `request_revision`, `started_at`, `report`, `checked_at`,
`findings`).

The text of Highbay's findings while the tests are `needs_changes`, for the
views page, with the build and the report they belong to (`report` is 0 when
the problems were found while writing the required tests, before any report).
`conflict` (`409`) in any other state, naming it; `not_found` when there is no
usable build.

### `list_builder_assignments` and `get_builder_assignment`

`GET /assignments/builder`, `GET /assignment-updates/builder?since_version=<version>`
(`wait_for_builder_assignment`) and `GET /assignments/builder/{change_id}`.
**Output:** `BuilderAssignmentList` (the open build's assignment while that
build is open, not dropped, and needs the builder—until a verification of it
passes with current inputs; empty otherwise), `BuilderAssignmentWait`
(`assignments` and canonical `version`, returning immediately when
`since_version` is omitted or differs, or after up to 30 seconds of server-side
waiting so workers without Chorus never busy-poll; traced without saving to
`traces.jsonl`), or one `BuilderAssignment`
(`change_id`, `request_revision`, `in_force`, `working_folder`, `gowork_off`,
`read`, `written_tests`).

The builder works in `working_folder`, inside `.highbay-build` on `highbay/build-<n>`
(never in the project folder), and runs Go with `GOWORK=off` when `gowork_off`
is `true`. On the first `get_builder_assignment` of a new numbered build, Highbay
joins `.highbay-build` to `highbay/build-<n>` at the build's base commit (first
committing any uncommitted files left on an earlier `highbay/build-<k>` branch
onto that earlier branch). `written_tests.state` is `not_used`,
`not_yet_accepted`, or `accepted` with the tests commit and the verdict's time.
Reading one assignment marks it read; listing changes nothing. `get_builder_assignment`
refuses with `not_found` (`404`) when there is no usable open build of that
change, and with `no_build` (`409`, when the open build was dropped),
`copy_off_branch` (`409`), `working_copy_busy` (`409`) or
`working_folder_missing` (`409`).

### `list_test_writer_assignments` and `get_test_writer_assignment`

`GET /assignments/test-writer`, `GET /assignment-updates/test-writer?since_version=<version>`
(`wait_for_test_writer_assignment`) and `GET /assignments/test-writer/{change_id}`.
**Output:** the list (the open build's assignment while that build is open, not
dropped, uses a test writer, and its tests are not yet `accepted`; empty
otherwise), `TestWriterAssignmentWait` (`assignments` and canonical `version`,
waiting up to 30 seconds when `since_version` matches and omitted from
`traces.jsonl`; after `report_tests_finished`, inspect both the first call
without `since_version` and subsequent waits, and as soon as the assignment is
absent or `progress.tests` is no longer `reported`—including when a fast check
finished before the first wait—call `get_test_writer_assignment` for the
verdict or `no_build` refusal), or one `TestWriterAssignment`:

| Field | Meaning |
| --- | --- |
| `request_revision`, `in_force`, `progress` | As in `get_build`. |
| `working_folder` | The project's folder inside the test writer's `.highbay-tests` working copy on `highbay/tests-<n>`. |
| `design_source`, `stories` | The design and Story as agreed at the built revision; later revisions do not change them. |
| `answers` | Each question of the agreed revision with the option the user confirmed (`id`, `question`, `answer`), in question order; empty when the revision asked none. |
| `examples`, `preserved_behaviors` | The revision's confirmation examples and preserved behaviors, exactly as the user confirmed them. |
| `required_tests` | One entry per finished flow: `story`, `flow_key`, `scenario`, `hook`. |
| `findings` | The text of Highbay's findings while `progress` is `needs_changes`; empty otherwise. The list carries only their number. |

The build saves `answers`, `examples` and `preserved_behaviors` when it
starts, so a revision proposed or adopted later does not change them. The
test writer may not read the change with `get_change`, so these fields are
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
`.highbay-tests` to `highbay/tests-<n>` at the build's base commit (first committing
any uncommitted files left on an earlier `highbay/tests-<k>` branch onto that
earlier branch). The test writer aligns the service interface in its copy with
the agreed design, writes the tests in `eval/` of `working_folder`, checks them
with `go build ./...` in `eval/`, which names any required method still missing,
and then reports. It leaves the Story table, `eval/design/story_tests.go`,
as it is: Highbay writes it from the agreed Story and generates `eval/gen/` when
`get_test_writer_assignment` marks an assigned build's assignment read, and
again at each report. Because the required tests are part of the module's
design, regenerating the module with `highbay gen -dir eval` keeps them. After
changing the test module's design, the test writer reports, and Highbay generates
the module again; it can also run
`highbay gen -dir eval` in `working_folder` first. Reading an assignment marks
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
card-level `examples[].id` or, on Studio 4-layer builds, flow-owned example IDs
declared on that statement's own Story scenario in `required_tests[].example_ids`),
and `explanation` (what the writer says its interaction or assertion exercises).
Both ID arrays are required, and at least one must name a requirement. One
scenario has one statement; a requirement may be named by several scenarios.
The server rejects duplicate or foreign requirement references before saving
a report. It checks scenario names against the test program it already lists,
including extra declared tests, without a second compilation or listing.
An unknown scenario produces a finding to correct the report statement.

Statements are the test writer's account; Highbay does not judge them. Missing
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
| `assignment_unread` (`409`) | The test writer has not read the open build's assignment; call `get_test_writer_assignment` first. |
| `copy_off_branch` (`409`) | `.highbay-tests` is not on `highbay/tests-<n>` or has a Git operation in progress. |
| `working_folder_missing` (`409`) | The test writer's working folder in `.highbay-tests` is missing or not a directory. |
| `conflict` (`409`) | Another revision than the assignment's, or the project stores verification settings and uses no test writer. |
| `not_found` (`404`) | No usable test assignment for this change. |

---

## Team supervision

The project server tracks each registered role, the work it owes on the
current build, and the status of its Herdr Core terminal and Chorus
connection. The browser sends messages through Chorus and opens live
terminals through the project server. An external coding session may
attach as the guide and take terminal input in its own client.

Build and Team offer installed agent, model, and permission choices. The
project saves choices by role and uses them when it starts a missing agent.
A project with configured tests needs only a builder. The page can suggest
using a second agent family when the build also needs a test writer.

### `get_team`

`GET /team` reads `team`, `channel`, `chorus_status`, `roles`, `saved_choices`,
and `dismissed_notices`. `chorus_status` is `connected` or `unavailable`.
Roles appear in guide, builder, test writer order. This read starts no
processes and marks no assignments read.

| Role field | Values |
| --- | --- |
| `role` | `guide`, `builder`, or `test_writer`. |
| `handle` | The role's Chorus handle. |
| `has_terminal` | Whether the browser can open the role's Herdr Core terminal. |
| `terminal_managed` | Whether Highbay started and manages `has_terminal` interactively (`false` when observed passively or when `has_terminal` is `false`). |
| `state` | `not_started`, `ended`, `starting`, `needs_you`, `working`, `waiting`, `error`, or `unknown`. |
| `attention` | `none`, `permission`, `question`, `auth`, `silent`, or `unknown`. |
| `assignment` | `unread` when the role owes a read, `nothing_owed` when a working role owes none, `no_work` when the build needs nothing from the role, or `unknown`. Guide reads `no_work`. |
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
both are empty). `to` accepts `team`, `guide`, `builder`, or `test_writer`.
Role targets become mentions in the project channel. Supply `reply_to` to reply
to a message in that channel. Highbay writes uploaded attachments as `0600`
files in `attachments-<project_id>/` (removing them if posting to Chorus fails)
and appends a structured attachment list naming each saved file path so coding
agents read attached files from disk without copying file contents into Chorus
channel history.

The first message to guide or team starts a guide when there is no active
one. Supply `guide_choice` to select its client, or let Highbay use the
saved choice or discover an installed default. One optional `context`
lets the browser request a separate new Change Card (`new_change` with
`scope: "separate_card"`), ask Guide for a free-form revision of an
existing Change Card (`refine_change`), include answers to revise
(`revise_answers`), or attach the selected architecture element
(`architecture_element`) or Story flow (`story_flow`). `new_change`,
`refine_change`, and `revise_answers` require `to: "guide"`, while
`architecture_element` and `story_flow` are valid for `guide`, `builder`,
`test_writer`, or `team`. A successful request returns the posted message.
An invalid selection or context returns `422`.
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
the guide reads lists each question's text with its answer. A message that
cannot be posted records nothing, so no answer is ever reported as waiting for
a guide who did not receive it. Highbay handles one such message at a time.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | `revise_answers` names a `change_id` with no card. |
| `conflict` (`409`) | `revise_answers` names a `request_revision` that is not the change's latest revision, or another revision became the latest while the message was being posted; the message was then sent and no answer was recorded. |
| `unprocessable` (`422`) | `revise_answers` carries no answer, or answers a question the revision does not ask. |

<a id="show_team_pane"></a>
### Terminal stream

`POST /team/roles/{role}/terminal-ticket` issues a single-use ticket for
the role's terminal, valid for up to 30 seconds. Use the ticket in the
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
existing Highbay-managed terminal for `role` (`guide`, `builder`, or
`test_writer`), if any, and starts a fresh managed terminal using the optional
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
their current sessions. An explicit guide choice can start an inactive
guide. An attempt to replace a running guide or use an invalid client
option returns `422`. A failed launch can leave saved registration and
choices for the next request.

### `list_team_agent_options`

`GET /team/agent-options` discovers installed agent executables and their
options. `build_roles` is `["builder"]` when verification settings name
the tests, or `["builder", "test_writer"]` otherwise. Each entry in
`agents` includes `client`, `program`, `title`, `models`, `efforts`,
`model_supported`, `thinking_supported`, `yolo_supported`, and optional
`yolo_effect`. A client that supports free-form model names can return an
empty model list.

### `dismiss_team_notice`

`POST /team/notices/dismiss` saves a project dismissal. Send `notice`
with `single_agent_family`. A successful request returns `204`.

### `ensure_team` (management)

`POST /project/team` returns existing `team`, `roles`, and `step` to the
server's management client. The call only reads project team metadata.

### `attach_guide`

`POST /project/attach-guide` registers an existing coding session as the
guide. Send its `client`, `hc_terminal_id`, and `ancestor_pids` when the
client provides them from a direct Herdr Core session. Highbay matches a
live local terminal to the project and registers `has_terminal: true`
when it can label that terminal. The result also includes `team` and the
guide's `handle`. A coding session registered without a matching terminal
uses its original client for terminal input.

The role credential is in `agents/<handle>` in the private project state
folder. `highbay stdio` binds the session with that bearer credential.
The guide uses the returned Chorus identity to communicate with the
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
- The test writer's accepted test program receives only `PATH`, `TMPDIR`,
  `HIGHBAY_LIVE_TARGET_KEY` and `HIGHBAY_LIVE_MODEL_GATEWAY`. It receives no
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
- The worked example's test module (`highbay init -example`) implements this
  contract: `override_prompt` replaces `<name>.helper.system`. As accepted written tests, its
  `LiveThroughGateway` function uses the model gateway, keeping provider
  settings out of the test program's and application's environments. Its
  `Live` function still serves a direct provider when an operator stores that module as the
  evaluator; that is the stored-evaluator profile above. It passes the
  gateway address it is given, such as `127.0.0.1:9090` or `localhost:9090`,
  to the application.
- [`examples/orders`](../examples/orders/README.md) implements it in its
  `prompts` service and replaces `orders.refund.system`; its evaluator's
  `Live` function uses a scripted model and needs no provider key.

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
exchange. If there are unsaved Change Card edits, welcome/new-change prompt
text, or unsent Architect composer text, the page removes the link from the
address and holds it only in memory (`#highbay-pending-link`). Save or choose
**Discard edits**, then choose **Open link**. A failed save keeps the inputs
and the guard. The link still expires two minutes after it was printed, not
after it was pasted. A used or expired link is reported as such. When the
server answers `401`, as it does after a restart, the page keeps everything
typed visible and copyable (`#highbay-session-ended`) and explains how to reopen
the workspace. Leaving with unsaved edits asks the browser to confirm.

Highbay Studio presents three task-focused surfaces without exposing internal
Chorus handles, channel names, or terminal dimensions:

| Surface | What it shows and does |
| --- | --- |
| **1. Studio Bar & Workstreams Board** | Single-row `48px` navigation with **Board** (`#highbay-nav-changes`), up to four quick Change tabs, **+ New** (`#highbay-new-change`), live **Architect** / **Builder** / **Tester** status chips (referencing internal roles `guide`, `builder`, `test_writer`), **Pause** / **Resume builds** (`set_build_paused`), and `⋯` (**Choose agent / model…** and **Support info…** modal `<dialog>`s). On an empty project, the workspace opens to **What would you like to build?** with live `initializing_phase` / `draft_state` status and auto-opens the first proposed Change Card. A single-change project opens directly to its Change Card. **Board** displays five columns: **Planning**, **Up next** (pointer-capture drag-and-drop plus `↑`, `↓`, and **Hold** calling `set_build_queue`), **Building** (at most one active build, with **Pause** and a **Stop…** confirmation `<dialog>` calling `drop_build`), **Ready to merge**, and **Merged**. |
| **2. Continuous Change Workspace** | Before **Agree**, one continuous planning document per Change Card: summary, **What you asked for** disclosure, sticky top **Plan Bar** with live section navigation (**Questions**, **Architecture**, **Journeys**, **Examples**, and conditional **Keeps working**) alongside the integrated readiness & **Agree** bar (`confirm_intent`, with clickable jump pills for remaining questions or incomplete examples and **✓ Plan ready** when settled), revision/proposal diff banner (**Next change**, **Hide highlights**, **Use the new plan** vs **Keep agreed plan**), compact **Saved from your earlier draft** bar (**Use my edit** / **Use my answer** / **Dismiss**) on concurrent edit collisions, **Questions for you** (single checklist where settled answers fold to one line, **More info** reveals each question's `explanation` on demand, inline custom answers and non-`draft_option` choices automatically dispatch `revise_answers` with an inline **Updating plan…** spinner, **Resend** while waiting, and **Retry** on send failure), **How it will be built** (`preview_architecture` service diagram and tools placed right below Questions both before and after **Agree**, with click-to-ask-Architect), **What it will do** (vertical Story journeys with **Won't be tested** on incomplete flows, post-run test badges, and **Change…**), **Examples** (2-line rows, **Judged by AI** on `model_judged`, inline **Edit** and **+ Add example**, and Tester coverage notes), and conditional **Keeps working** (hidden when `preserved_behaviors` is empty). Pressing **Agree** switches immediately to a dedicated **Building** tab (`#highbay-mode-building`, alongside **Agreed plan** `#highbay-mode-plan` unless a proposal or draft edit awaits attention): a 4-step `<progress>` track (`Workspace` → `Acceptance tests` → `Implementation` → `Verification`), header toolbar with **Diagram**, **Revise plan…**, **Restart build…** (`#highbay-rebuild-change`), and **Stop build…** (`#highbay-change-drop-build`, with **Ask Architect to refresh plan** recovery after stopping), live **Tester** & **Builder** cards with **Message** steering (`#highbay-message-tester`, `#highbay-message-builder`), auto-expanded test findings via `get_test_findings`, scenario outcomes with **Show failing only**, **Binaries built by this run** when promotion is configured, contextual **Live preview & AI model** for AI services or active live targets, and **Approve & Merge into `<target_branch>`** calling `approve_and_merge` (with **Merge into `<target_branch>`** retry via `merge_change` when Git refuses merge after approval). |
| **3. Conversation Rail & Live Agent Terminal** | Desktop (`>= 1080px`) renders a two-column layout with the drag-and-keyboard-resizable conversation pane (`#highbay-conversation-resizer`) beside the workspace, plus **Maximize** / **Split view** (`#highbay-conversation-maximize`, `Escape` to restore split view), clean GFM message rows (tables, blockquotes, fenced code blocks with **Copy**, reply quotes, recipient tags, and path-scrubbed attachment pills), an inline wave-dots live agent activity row (`#highbay-conversation-activity`) when sending, awaiting a reply, actively working, or paused for terminal input, and an always-visible auto-growing composer card (`#highbay-composer-form`) with active-build `To: Architect | Builder | Tester | Team` recipient routing (`#highbay-composer-recipients` plus leading `@builder` / `@tester` / `@architect` / `@team` prefixes; outside an open build, messages target `guide`), `↑` / `↓` draft-preserving prompt history, and `+` file, screenshot, drag-and-drop, clipboard paste, and plan-context attachments. It auto-docks the **Live Agent Terminal** beneath the workspace when managed roles run or need input—toggled anytime from the Studio Bar role pills, with relevant **Architect** / **Builder** / **Tester** tabs, **Restart** (`restart_team_role`) and **Copy output**, top drag and keyboard resize sash, wide-screen (`>= 1280px`) **Split** view, interactive `observe=false` xterm.js + `FitAddon` sizing for Highbay-managed terminals (with **Waiting for your input** when `needs_you`), **View only** `observe=true` streaming for user-attached terminals, bottom tailing with scrollback + **Jump to live output**, and `Ctrl+Shift+Escape` focus escape. Narrow viewports (`< 1080px`) switch one surface at a time via **Board / Change**, **Architect**, and **Agents** tabs. |

The page keeps one `wait_for_changes` read open and re-reads only what changed,
pausing while the tab is hidden and retrying with exponential backoff (`5s` up
to `30s`) when the server is unreachable.

**What the page never shows or does.** It never shows prompt text or
structural `diff` results, and it starts no live target and sends no prompt
draft: the Builder does those.

**Browser policy.** The page is a fixed shell with no project data, built
from [`ui/checkpoint/`](../ui/checkpoint/). It sends only the operations
listed in `PAGE_OPERATIONS` in [`ui/checkpoint/build.mjs`](../ui/checkpoint/build.mjs),
whose request types and result validators are generated from the OpenAPI
description, and refuses an answer that does not match. A top-level browser
navigation to `GET /views` may come from any site when marked
`Sec-Fetch-Mode: navigate` and `Sec-Fetch-Dest: document`, including a browser
extension opening the link. This serves only the fixed shell, with `no-store`;
the one-use credential stays in the fragment. Cross-site iframe and fetch
requests to the shell are refused. The address/Origin checks remain in force,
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
collector to set up. On the views page, open `⋯` → **Support info…** (showing
each span's caller role, safe failure summaries such as container-check
timeouts or engine errors, and **Copy support info**); agents use
[`list_traces`](#list_traces).

**What is saved.** Every call by the guide, the builder or the test writer,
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

### Reference platform: `examples/orders` and `examples/orders-eval`

An order-refund service and its separate evaluator, which checks payment
effects, manager approval, worker recovery and token budgets.

[`examples/orders`](../examples/orders/), the application:

- [`design/`](../examples/orders/design/): the public `orders` HTTP service
  (`chat`, `run_status`, `approve_refund`), the `prompts` service that
  follows the [live target prompt contract](#live-target-prompt-contract),
  internal `commerce` and `payments` services, the `refund` agent
  (`Inject("tenant_id", "customer_id")`, `BoundedResult`, `Confirmation`),
  and the C4 model in [`gen/structurizr/model.json`](../examples/orders/gen/structurizr/model.json).
- [`AGENTS_QUICKSTART.md`](../examples/orders/AGENTS_QUICKSTART.md): the
  generated guide for coding agents.
- [`internal/orders`](../examples/orders/internal/orders/): the refund rule.
  An order total up to \$50.00, tax and shipping included, is refunded as
  store credit at once; a larger total is refunded to the card after a
  manager approves. Prompt changes are accepted only with the live key.
- [`internal/assistant`](../examples/orders/internal/assistant/): runs the
  `refund` agent, resumes after the manager's decision, and keeps runtime
  prompt overrides in memory.
- [`internal/refundflow`](../examples/orders/internal/refundflow/): a durable
  Temporal workflow that refunds each order exactly once.
- [`internal/runstore`](../examples/orders/internal/runstore/): a
  transactional SQLite store for `goa-ai` runs.

[`examples/orders-eval`](../examples/orders-eval/), the evaluator: its
[acceptance tests](../examples/orders-eval/acceptance/acceptance_test.go)
boot the application against
[commerce and payment simulators](../examples/orders-eval/sim/) and a
[scripted model](../examples/orders-eval/scriptedmodel/), and run five
scenarios (`store_credit_within_limit`, `card_refund_needs_manager`,
`refund_survives_worker_crash`, `pending_approval_survives_api_restart`, and
the hidden `other_customers_order_refused`) plus a token-budget regression.
See [`examples/orders/README.md`](../examples/orders/README.md) for a
walkthrough.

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
| Story and Orders evaluator | All ordinary tests of both modules, selecting each module's own Go toolchain. |
| Orders | All ordinary Orders tests with its module toolchain. |
| Build profiles | Ordinary product linking, then build and full vet for `e2e`, `scaffold`, `herdr`, `browser` and `e2e,docker`. The combined Docker profile includes its container tests; `docker` alone adds none. |
| Generated contracts | Formatting, concurrency-owner checks, TypeScript, root/target-prompt/example Goa regeneration, page consistency and Node consumer tests. |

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
names belong only to the page groups. Separating the other plain packages
from concurrency owners removes the old serial job phase without reducing
race coverage. Every command uses `-count=1` and full vet. No job reruns the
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
Orders and Orders Eval with their own dependency versions and plain/race
selections, including the tagged acceptance tests. Only trusted non-pull-request
runs publish missing archives. A later test failure or timeout does not
invalidate these compiler inputs or prevent their reuse; checks still run
in their existing jobs. Producers have a separate 20-minute backstop; the full
root jobs keep their 30-minute backstop and package alarms. Preparation and
tests no longer consume one shared job budget. These bounds are not measured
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
native inputs: `net`, `os/user`, `runtime/cgo` and the race runtime. Orders'
`modernc.org/sqlite` dependency is pure Go. Go's own action keys include the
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
intact dependency-repair journey through one server, then the container owner's
`TestContainerEngineEndToEnd` and `TestLocalEngineContainerLifecycleFacts`.
It keeps `-tags=e2e,docker`, race instrumentation, the journey's 40-minute
package alarm, the container owner's 20-minute alarm and the 50-minute job
backstop. Pull requests do not execute this job automatically. To run the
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
GOWORK=off go -C internal/project/testdata/story-fixture mod edit -require=github.com/goadesign/highbay/story@v0.0.0-20261125231720-7e4be2233e61 -require=goa.design/goa/v3@v3.36.1-0.20261127003656-164e9345c403 </dev/null
GOWORK=off go -C internal/project/testdata/story-evaluator mod edit -require=github.com/goadesign/highbay/story@v0.0.0-20261125231720-7e4be2233e61 -require=goa.design/goa/v3@v3.36.1-0.20261127003656-164e9345c403 -require=goa.design/goa-ai@v0.90.1-0.20261130065755-5c966801c82a </dev/null
GOWORK=off go -C internal/testmodule/testdata/goa-goaai-dsl mod edit -require=goa.design/goa/v3@v3.36.1-0.20261127003656-164e9345c403 -require=goa.design/goa-ai@v0.90.1-0.20261130065755-5c966801c82a </dev/null
GOWORK=off go -C internal/project/testdata/story-fixture mod download all </dev/null
GOWORK=off go -C internal/project/testdata/story-evaluator mod download all </dev/null
GOWORK=off go -C internal/testmodule/testdata/goa-goaai-evaluator mod edit -require=goa.design/goa/v3@v3.36.1-0.20261127003656-164e9345c403 -require=goa.design/goa-ai@v0.90.1-0.20261130065755-5c966801c82a </dev/null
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
This runs the verifier, generation, starter, whole-project journey and Orders
acceptance suites alongside complete native ordinary coverage. Once manual
dispatch is available, it can check a candidate head before merging. Tagged jobs
select only their named roots: ordinary CLI, verifier and scaffold tests belong to the full
root partitions, and ordinary acceptance budget and hook tests belong to
the ordinary Orders evaluator owner. The separate journey job owns the
whole-project journey; the verifier retains its macOS and Linux profiles. The workflow lists
each selected set explicitly, so adding a build tag does not rerun ordinary
tests in another job. **Full / generation** uses a
60-minute package alarm and a 70-minute job backstop for the suite's project
compilations on slow runners, including cold builds. The job limit also
covers setup and downloads. These are execution bounds, not measured
completion times or a reduction in compilation work.
Passing ordinary checks or compiling tagged files does not prove the tagged
paths that build and execute candidate code. Changes to candidate execution
or starter generation need the applicable full suite. On macOS, with the
Temporal CLI for the first three:

```bash
(cd examples/orders-eval && go test -race -tags e2e ./acceptance)
go test -race -tags e2e ./internal/verify
go test -race -count=1 -tags e2e ./cmd/highbay
go test -race -count=1 -timeout 60m -tags scaffold ./internal/scaffold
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
├── cmd/highbay/                   # The highbay command: project start and stop, settings, init, preview, diff, gen, verify, approve
├── design/                      # Goa design of the server's contract
│   ├── design.go                # Change Cards, checks, live target, verification, approval
│   ├── changes.go               # The change list and the views page's waiting read
│   ├── builds.go                # Builds and the builder's and test writer's assignments
│   ├── build_start.go           # A build start's saved build, team outcome and refusals
│   ├── team.go                  # The user's team read and actions
│   ├── project.go               # Management: identity, team, stop, browser link
│   ├── story_refresh.go, traces.go, cp1_analysis.go
│   └── targetprompt/            # The live target prompt contract
├── docs/                        # How it works, reference, architecture playbook, product direction, Story test design
├── examples/
│   ├── orders/                  # Reference order-refund platform
│   └── orders-eval/             # Its evaluator, simulators and acceptance scenarios
├── gen/                         # Generated HTTP, JSON-RPC and MCP code (never edited by hand)
├── internal/
│   ├── controlplane/            # Change Cards, builds, judging reports, checks, live target, verification, approval, operation policy, views page
│   ├── project/                 # Project state, credentials, browser sessions, the team and its supervision
│   ├── testwriter/              # The test writer's working copy, the check of its tests, and their commit
│   ├── verify/                  # Verification runs, the builder view of reports, and approval checks
│   ├── verifyrun/               # Supervised verification and live-target processes and run directories
│   ├── designeval/              # Design evaluation and the C4 extractor
│   ├── diff/                    # Structural design and dependency diff
│   ├── goldenpath/              # The Golden Path playbook and decision component catalog
│   ├── scaffold/                # The highbay init starter and its templates
│   ├── traceview/               # The saved operation diagnostics
│   ├── genpublish/              # Atomic replacement of generated folders
│   ├── targetprompt/            # Generated client of the live target prompt contract
│   ├── procgroup/               # Process groups for the commands Highbay starts
│   ├── abspath/, renameat/, shquote/   # Path resolution, atomic renames, shell quoting
│   └── testmodule/              # Go module fixtures for tests
├── story/                       # The Story language, a separate Go module
├── ui/checkpoint/               # Views page source; build.mjs writes checkpoint.html, its types and the decision catalog
└── verify/
    ├── candidate/               # Builds and runs agent-written code: pinning, environment, process groups
    └── suite/                   # The evaluator suite command contract (suite.Main)
```
