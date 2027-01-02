# Highbay browser workspace

Keep the existing journey, keyboard behavior, and visual layout when changing
shared code. A person should discover the next available action from the work
on screen. Remove a label that only repeats its button, placeholder, or stage.
Name the action that restores an unavailable capability.

Give a first-use screen one instruction for what to enter and use wording
that works before Highbay knows the system's name. Let the next action
identify whose turn it is. Report a quiet result only where the person
opened a view expecting that result.

Use familiar icons for Back, Close, Expand and other standard actions. Give
each an accessible name, a tooltip, and a touch target. Use a text label when
the difference matters, as in opening one test versus the full check log.

## Product names

Use the same name for a thing wherever it appears, including headings, buttons,
status, errors, counts, accessible names, guides, and mockups. A request is a
request from Discover through Merged, even when it shares a build with others.
Name its state or what the person can do when that information matters.
Call the Architect, Skeptic, Builders, and Tester the agents when referring to
them together. Use team for the people working on the project.
When renaming a label, search the repository for its previous wording and read
the affected screen tests for partial matches. Update the assertions that rely
on that wording.

| What the person sees | Name |
| --- | --- |
| The work they ask for, with their words and files | Request, attached files |
| The Architect’s design for that request | Proposal, version, agreed design |
| A saved edit or answer applied to that design | Design update |
| A choice they need to make and the choice they made | Question, answer, design decision |
| A default they can correct | Assumption |
| The Skeptic’s review and its details | Independent review, review record, finding |
| Automated checks of the design | Design checks |
| Choosing the proposal for a build | Agree, agreement |
| Keeping a proposal for later | Not now, Kept for later |
| Leaving one request out of a build and putting it back | Set aside, Resume |
| Project and request navigation | Work, Requests and designs, Current design, Discover, Design, Build, Validate, Merged |
| Parts of a design | Outcome, flow, branch, step, example, backward check, system boundary |
| Reading the design | Overview, All flows, Walk the design, Architecture, Contracts, Goa source, Design doc, Before and after, History |
| Editing or restoring a design | Markdown, History, Restore this version |
| Implementation and its requests | Build, In this build, Requests in this build, Requests for the next build |
| Work within a build | Prepare, named services, Acceptance tests, Verify |
| Executing checks and reviewing the result | Verification, scenario, test, verification run, verification result, Evidence & runs, Try it live, Check again |
| Accepting a passing result into the project branch | Approve and merge, approval, Merged |
| Running work and actions waiting for the person | Activity panel, checklist, Details, Between steps, Last report, Needs you |
| The agents and their controls | Architect, Skeptic, Builder, Tester, Agents, Project channel, Open terminal, Models |
| Existing-repository setup | Repository readiness, baseline tests, migration, test repair |
| Help and diagnostics | Reference, Support info |

## Experience rules

**Overall test:** Within five seconds on any screen, the person can tell what is
happening, whether they need to do anything, and what they can do if they want to.

1. **Work in progress vs. settled silence.** While work is underway, name it
   quietly where its result will appear. When the view is settled, its content
   and its action speak, with no extra "nothing needed" line. Delete any notice
   with no action and no explanation.
2. **Red only when the person must fix something,** and always with the fix next
   to it. An agent's revision, a refresh, a reconnect, or a race the system
   resolves is never styled as an error.
3. **Follow the work.** When an agent saves a newer version of what the person
   is viewing:
   - **Live reader:** follow the newest published version in place without adding
     a browser history entry or moving scroll/focus, replacing the quiet
     work-underway line in place.
   - **Deliberately opened history:** stay on that saved version (tracked
     explicitly, not inferred from a revision parameter alone) and offer
     `"Earlier version · Go to latest"`.
   - **Active answer or correction:** keep the exact version being edited and
     all unsent text. When a newer proposal arrives, offer **Review updated
     proposal** beside the edit and announce the update once without moving
     focus. Keep each draft associated with its saved version until the person
     acts on it. If a save fails, tell the person to copy their answer before
     leaving. Clear the warning when the answer is saved, sent, or cleared.
   - Apply deferred focus and scroll once, when the intended item renders.
     Clear the pending action when the person moves on or the destination is
     gone. Verify where focus and scroll settle after the update.
4. **The system resolves what it can.** Handle stale reads, conflicts, retries,
   and reconnects without the person, truthfully. Only a decision requiring
   human judgment reaches the screen.
5. **Live state is true and spatially stable.** Working, needs you, done, and
   can't tell come strictly from state Highbay observes — never from model
   claims of readiness or blockers. Anything that can go stale shows its age.
   Nothing spins or pulses without fresh evidence, and non-working states
   (`needs_you`, `waiting`, `ended`, `error`) clear active working motion
   immediately. Keep the last accepted checklist for the current assignment
   visible across momentary turn pauses until the assignment finishes or is
   replaced. Show each live status in one place. Keep the stage's reading
   position steady (`CLS = 0`) and keep active failures visible during recovery.
   Fit Activity to its content when it opens, up to the chosen height on
   desktop and the viewport limit on phones. Keep that height as roles arrive
   and leave.
   When an existing card moves across a
   newly inserted card, reserve the new card's space and reveal it after the
   movement. For reduced motion or an explicit focus action, show the card
   immediately.
   Give live lists a stable starting order from the server. While an action
   queue is open, append new rows below the ones the person already sees.
   Keep row state, focus, and keyboard selection tied to the item's ID when
   the list changes or the item changes sections.
   Popovers, action menus, pickers, and notices close at once. Only opening
   animates. A closing surface never covers or catches taps on what comes next.
6. **Show the work, calmly — no stopwatches.** Progress is the result growing:
   Flows appearing, checks passing, and plain-English updates inside a fixed
   frame. Never show fake percentages, time estimates, or ticking 1-second
   elapsed stopwatches in active status chrome; reserve duration formatting for
   completed run details or genuine stall thresholds.
7. **Put each item in its own place.**
   - **Center Stage** holds the artifact across Work, Current design, Discover,
     Design, Build, and Validate. Keep tabs and reading positions fixed while
     activity changes. Put a reason the person cannot act beside that action.
   - **Agents** opens one panel with Activity and Project channel: below the
     stage, or at its right on a window of 1360 px and wider, where the stage
     keeps at least 920 px. The window's width alone decides the place, so
     the panel never changes sides while the person works.
     Resize it at the edge with a pointer or with the separator's arrow keys.
     Right width and bottom height are saved separately across layouts.
     Activity shows work outside the current stage. An agent's card shows their
     state and checklist and opens the questions for their request. Open the
     original question in Project channel from the selected card. Without
     an open question, the card can find the agent in Project channel.
     A reply keeps its original message as new posts arrive. If the question
     closes while the person writes, Activity keeps the unsent words available
     to copy or discard.
     Open terminal shows the selected role's session inside the panel with a
     switcher and All agents to go back. On a tight side dock, put the keyboard
     exit below the role and controls so the shortcut and the name stay readable.
     Models opens from the panel header.
     Below the stage, the panel's header sits on Project channel's column for
     every tab, and the stage scrolls above the panel. At the right, the
     stage's layouts follow the width left beside the panel. On phones the
     collapsed row is a shelf, and a virtual keyboard for a stage editor
     hides the shelf while keeping the person's place.
   - **Detail pane** holds supporting material the person opened to read.
   - **Needs you** holds requests and actions that require the person,
     including unanswered messages, decisions, and approvals.
8. **Honest agency & zero synthetic speech.** `Dismiss`, `Hide`, and close
   controls never post chat text to Chorus or wake an agent; silent dismissal
   uses the server-owned `dismiss_person_question` contract and persists across
   reloads. Only an explicit human `Send` posts a message or wakes an agent.
   Never use ambiguous conversational labels such as `"Got it"` for dismissals.
9. **Failure-state & Day-2 honesty.** When design evaluation fails without a
   prior evaluated snapshot (`refresh_state === "failed" && !stale`), show the
   failure explanation consistently on every evaluated tab (`All flows`,
   `Architecture`, `Contracts`) and suppress empty `FLOWS 0` or dead filter
   skeletons while keeping `Goa source` and `Design doc` readable. Exercise
   multi-paragraph messages (>450 chars, word-safe wrapping with zero mid-word
   chops), multi-item queues, and Day-2 states in `uxplayer`.
10. **One primary action per view,** placed next to the content that justifies it.
    Use the shared secondary button for standalone actions such as Attach files
    and Dismiss in the merge confirmation. Keep the label and outline visible
    before hover or focus, including on a phone. Keep Dismiss quiet in the inline
    design update notice beside Undo and links to changed content. Use links
    for destinations and disclosures for expandable content.
11. **Same kind, same place, same look** across Discover, Design, Build, and
    Validate for status, decisions, and agent activity. Sibling views of the
    same subject (such as Overview, Walk the design, and Needs you) share one
    blocker and readiness presenter so blockers, ordering, and recovery actions
    stay consistent across screens.
12. **The person's words, no internal plumbing.** No revision hashes, IDs, raw
    handles, or internal state names. Every displayed string comes from
    Highbay's fixed wording, a value Highbay holds, or text a named agent writes
    into a named field.
    Put outcomes and next actions in the main view. Keep the original evidence
    one action away and present it in a form the person can read and use.
13. **Never lose what the person wrote.** Unsaved text and attached files
    survive a refresh, a new revision, a reconnect, an expired or rejected
    link, and navigation. A draft tied to an older version says so and never
    overwrites or discards user input before an operation succeeds.
14. **Steering is always one step away.** From anywhere, the person can message
    the agents, open an agent terminal when needed, or pause active work.
    Engineering depth is available on demand and never in the way.
15. **Silence at rest, proportional diagrams, and scale discipline.** Omit zero
    counts and `"nothing found"` lines unless the user opened that record
    expecting a result. Never hide existing content behind a control that
    unfolds it in place; show it, or open it in its own place with a labeled
    action (an inline action that starts an edit or answers a question under
    its subject is not hiding content and stays where it is). Keep embedded
    diagram typography fixed regardless of step count, omit redundant diagram
    boxes for single-participant linear sequences, never flatten child branches
    or examples into a top-level index, and verify outlines and pickers at both
    minimal (`1–2` items) and realistic (`15+` items) scale with zero raw IDs
    or clipped inputs.
16. **Each rule has an unconditional CI check.** Browser and UI tests run the
    real server through the zero-LLM UX scenario player
    (`TestUXScenariosInBrowser`, CI job `Full / ux-scenarios`), asserting
    unconditionally in regular CI: scenario completion, zero CSP/console errors,
    zero horizontal overflow (`OverflowPx === 0`), zero clipped inputs
    (`ClippedInputs === 0`), zero stopwatches (`Stopwatches === 0`), zero raw
    handles in non-lookalike prose (`RawHandles === 0`), layout stability
    (`CLS <= 0.01`, `DeltaX === 0` on global bar anchors), multi-paragraph
    word-safe wrapping, silent `Dismiss` with zero Chorus posts or agent wakes
    surviving reload, explicit `Reply` with `reply_to` pre-bound and composer
    focus, failed-evaluation suppression across evaluated tabs, and GPU-only
    CSS keyframes, while capturing desktop/phone filmstrips in light and dark
    themes. Review blocks on any violation.

To run one scenario with `TestUXScenariosInBrowser`, unset
`HIGHBAY_UX_SCENARIO_GROUP` and set `HIGHBAY_UX_SCENARIOS` to its name. Use
`.github/scripts/go-test.sh` or set `HIGHBAY_UX_BUILD_CACHE` to the absolute path
from `go env GOCACHE`. The Go subtest filter applies after the browser driver
has already run the configured scenarios.

To run one nested page test, name both its parent and the test:

```sh
node --test \
  --test-name-pattern='^Project channel and live workspace rows preserve reading and focus$' \
  --test-name-pattern='^the diagram key and missing-call reasons follow what the viewer drew$' \
  ui/build_test.mjs </dev/null
```

Check that the output lists the nested test. A filter that leaves it out can
still pass, because only the parent ran.

To review the real UI interactively without LLMs or Docker, run:
`go run ./internal/uxplayer/cmd/uxpreview --scenario <name> --open`
(`build-turn-pause`, `verify-repair-recovery`, `identity-wake-spoof`,
`design-scale-reading`; commands: `step`, `state`, `reset`, `scenario <name>`,
`link`, `quit`).

## Source ownership

- `src/types.ts` is generated from the Goa HTTP contract. Use `src/transport.ts`
  for requests so the workspace sends and validates the generated shapes.
- The build checks `src/model-viewer/` against the Model version in `go.mod`.
  When changing that pin, use the pinned `mdl viewer-bundle` to refresh these
  files. Use the shared diagram component to draw diagrams.
  `src/workspace-bootstrap.tsx` turns on the diagram font once for the page.
- `src/domain/` owns shared product names, addresses, and file transformations.
  `src/ui/` owns controls, page frames, and shared domain primitives.
  `src/features/` composes them for individual journeys. Combine different
  features in `src/app.tsx` and its root `src/workspace-*.ts(x)` controllers,
  keeping every handwritten TypeScript module under 1,000 lines.
- Remove directories that only wrap another directory in `src/`. Use
  `highbay-workspace-` for the workspace page's root, status, and view IDs.
- All CSS lives in `src/styles/`, split by layer and surface (`reset.css`,
  `tokens.css`, `primitives.css`, `controls.css`, `dock.css`, `review.css`, `diagram.css`,
  `diagram-card.css`, `frame.css`, `stage.css`, `attention.css`, `overview.css`, `walk.css`, `project.css`,
  `design-doc.css`, `design-updates.css`, `delivery.css`, `verdict.css`,
  `team.css`, `models.css`, `live-work.css`),
  with each stylesheet kept under 750 lines and imported with an
  explicit `layer(...)` in `index.css`. Port design board tokens and shared
  styles directly into these sheets rather than approximating styles per page.
  Define colors in `tokens.css`, and select a palette with the browser theme or
  `data-theme`. Each standalone CSS class has one owning stylesheet; give each
  control one static class and express variants with typed attributes such as
  `data-variant` and `aria-selected`.
- Frame every feature view with `WorkspaceStage` (`StageLead`, `StageRail`) from
  `src/ui` instead of rendering `<main>` in `src/features/`. Never render native
  `<select>` anywhere in `src/` or classless form primitives in `src/ui`. Give a
  control its variant through props. Keep layout classes on the enclosing HTML
  element.

## Shared controls

| Export | Use |
| --- | --- |
| `Button`, `LinkButton` | Advance a task or open a view from a text action. |
| `ActionAvailability` | Pass whether an action can run to `Button`'s `availability`: while the workspace reconnects the button keeps focus, reads as unavailable and ignores presses; only a lasting reason disables it natively. `busy` marks the person's own outstanding request. |
| `RECONNECTING_NOTICE` | Single wording shared by the page reconnect banner (`WorkspaceNotices`) and active `ModalDialog` reconnect status strip (`availability="reconnecting"`). |
| `Badge`, `Alert` | Display an observed status or group a message with a recovery step. |
| `MessageReplyUnconfirmed` | Keep a message draft open after a lost reply and offer to open or refresh Project channel. |
| `ExternalBranchRecoveryLink` | Link directly to the Reference section for freeing a reserved build branch held by an external working copy. |
| `FileInput`, `Textarea` | Keep native file selection and themed multiline editing. |
| `Checkbox`, `TextInput` | Choose a labeled boolean or single-line text setting with themed controls. |
| `Select`, `SelectOption` | Choose one option from a themed Radix combobox list. |
| `useOpenListOrder` | Keep visible rows in place while a list is open, append new rows, and start from the current order when it opens again. |
| `useFocusOnRemoval` | Move focus to a view's heading, without scrolling, when a reread removes the control that held it; focus the person moved elsewhere stays. |
| `isVisibleTarget` | Check whether a connected control or heading is visible before returning focus to it. |
| `DropdownMenu`, `DropdownItem` | Open a set of actions with keyboard navigation and focus return. |
| `Dock`, `DockTabActive` | Open the Agents panel below the stage (resizable) or at its right on a wide window, with accessible tabs and portaled menus that close when their anchor becomes inactive. |
| `claimAgentsSlot`, `agentsWaiting`, `useAgentsWaiting`, `waitingDetailReturnFocus` | Give the place at the stage's right back to the Agents panel when the person asks to see it, and tell whether the open panel waits behind a detail pane, so the Agents box shows it instead of closing it. A side or overlay `DetailPane` takes that place when it opens; the other pane waits hidden with its state, and the Agents panel names a waiting detail so the person can bring it back. Closing from Agents returns focus to the same waiting detail when it is still open. |
| `Popover` | Open a small set of choices beside their action. |
| `EditorSuggestions` | Position suggestions beside an editor outside scrollable panes and keep focus in the editor. |
| `AgentChoiceFields`, `LaunchChoicesBox` | Show installed agent capabilities and the choices for a role's next launch. |
| `AgentDiscoveryNotice` | Show progress while Highbay checks for installed agents, and offer a retry if the check fails. |
| `CheckInstalledAgentsButton` | Check which coding agents and launch options are available from Models, Discover or Build. |
| `LaunchOptionsNotice` | Name each installed client whose options could not be checked and point to Check installed agents. |
| `renderMessageMarkdown` | Render a channel message and copyable code blocks as React elements. |
| `ProjectChannelAudience` | Before the person sends a message from Highbay, say that everyone in Project channel can read it. An action with a fixed recipient also names the agents it notifies, adding the agents the person mentions only where the post carries words they typed. |
| `headingIDs`, `resolveDocumentSection` | Give a design document's headings their section IDs in document order and resolve exact links from repository Markdown to those IDs. |
| `documentReadingPlace`, `addressFromReadingEntry`, `setDocumentReadingReturn`, `isReturningToDesignReading`, `returningOverviewRevision`, `restoreDocumentReadingPlace`, `restoreWorkReadingPlace` | Save the activated link and its reading position in the browser entry. Back and Forward restore the source link and scroll position. If Work finishes rendering without a waiting group, consume the waiting return so later requests leave the reader in place. Reload restores a proposal Overview before routing to a newer design or Build. Opening a document directly focuses the section in its URL. |
| `returningFlowLink` | Reopen the group holding the saved action link before browser history restores its focus and scroll position. |
| `proposalAnswerDrafts`, `saveProposalAnswer`, `clearProposalAnswer` | Keep unsent answers under the revision the reader edited. The latest proposal can show an earlier draft for an unchanged question or offer it separately for recovery. Moving an earlier draft requires a successful save in the current revision before it clears the earlier value. An answer or discard clears only the stored value the reader acted on. |
| `DesignCheckLocation` | Show where a design check found its problem, opening the design's document at the section around the line when the design in view holds it and no edit of that document is shown in its place. |
| `DocumentEdits` | Read the person's unsent or sent edit of a design document, which the document view shows in place of the checked text. |
| `DesignMarkdown`, `createDesignMarkdownResolvers` | Render read-only design Markdown with `@symbol` chips, links to design files and saved repository references, generated provenance bands, and evaluated diagrams. Use the same resolvers in `DesignDocument`. |
| `SplitPane` | Render a resizable desktop two-pane layout with pointer drag, keyboard resizing, double-click reset, persistence, and mobile single-column collapse. |
| `Icon` | Add a decorative shape to an already named control. |
| `ModalDialog` | Open a centered dialog or right-hand side sheet using the browser's modal behavior. |
| `isBehindDialog` | Check this before a page-level Escape handler acts. While another dialog covers the control, leave Escape alone so the browser closes that dialog first. |
| `CopyRecoveryDialog` | On a refused explicit copy, open the exact requested text in a selected read-only field and return focus to the initiating control on close. |
| `CopyRecoveryText` | Show the exact text the person needs to keep in an existing dialog. Focusing the read-only field selects its contents for copying. |
| `RetryReadButton` | Read saved files again after one could not be opened. The button says **Retrying…** until the read ends. |
| `UnreadableState` | Say which saved request or build history Highbay could not read and offer the one step the server names: the copied reset command, Retry, or a new request. Use it on the request's own page and in the project list for state without a page. |
| `WorkspaceReloadContext` | Keep the same reload action reachable in the workspace bar and in action dialogs once the open page's build differs from the server's. |
| `AgreedDiagramExportContext` | Give every diagram of an agreed design the page's request for its server-rendered SVG. `DesignDiagram` requires it for agreed designs, except in an option preview, which saves the page's own drawing. |
| `WorkspaceWriteButton` | Disable buttons that send changes when the page needs to reload. The same view can still offer controls that read saved work. |
| `workspaceWriteAvailability` | Disable actions that send changes when the workspace needs a reload and preserve the current reconnect behavior. |
| `canFocusCopyRecovery` | Let a pending copy refusal open its recovery field only when focus has stayed with the copy action or the page has no newer focus. |
| `writeClipboardText` | Report whether the clipboard accepted the requested text so the caller can offer manual recovery after a failure. |
| `DetailPane`, `DetailPanePlace`, `DetailPaneProps` | Open reading detail beside the work (saved answers, independent review, assumptions, design checks, design history, check output) in the rail, side, overlay, or sheet place without hiding or blocking the page. For header navigation, the place decides the desktop close control ("← Back to {returnTo}" for rail/sheet, × named "Close {title}" for side/overlay); `returnTo` is required for every place because the phone sheet's 48 px back button is named from it. The pane owns heading focus on open, Escape while focus is in the pane, and focus return to the opener. A host can set `back` to return to a parent view within the pane and pass `bodyRef` to restore its reading position. A rail pane runs from its host column's left edge and the stage body's top edge to the window's right and bottom edges: the pane records its resting top in `--dp-rest-top` (re-recorded by a `ResizeObserver` on the host column, stage body and design studio header when layout moves it — never on scroll), and CSS moves its top from there flush under the app bar as the window scrolls, so the change head, step bar and tabs stay visible above it at rest. Hosts render it inside the column it replaces (`.dp-slot`), and `returnTo` names that resting column content — the submitted-request card (`.req-card`), the flow context, or the diagram. An overlay pane anchors by layout inside its host stage container (below the Design tabs) at `--dp-overlay-width` (480px); hosts that inset a canvas by the pane read that token. |
| `SourceCode` | Show source read-only: Go tokens in the theme's source colors, line numbers outside the copied text, long lines wrapped at spaces and after the slashes of quoted paths with a hanging indent, and marked lines. It never scrolls sideways. |
| `ServiceImportSource` | Show a committed file's refused service-import findings and marked `SourceCode` lines (or its omission note when non-text or too large) across Discover and Proposal architecture reviews. |
| `FileVersion`, `FileComparison` | Show one version of a file (its text, no file at the path, or why the text is not shown) and one labelled comparison of two versions (hunks, a metadata-only change, or why there is no text). Every owner file reader renders file contents through these two. |
| `FileReviewEntry`, `FileReviewRows`, `FileReviewPager` | List one page of files in Discover, Build, Agreement, and Validate. Show non-regular paths as text. Show the caller's accurate range and Previous and Next actions. The caller owns file identity, counting, and returning focus to the selected row. |
| `FileReviewTabs`, `FileReviewTab` | Render one file version or comparison at a time. The caller supplies each tab's label, identity, and content. |
| `FileReviewVersions` | Switch between one file's Diff, Before, and After views with keyboard-operable tabs and the shared file renderers. |
| `CheckLogText` | Show received check output in one reading region. Keep the visible text in place through wrapping changes. End in the whole log follows pages already arriving. End inside a named test reaches the last line received for that view. |
| `preservePaneSource` | Keep the visible source text in place when its scroll area resizes. Call it after restoring a saved position or opening a marked line, and dispose it when the file or excerpt changes. |
| `preservePaneProse` | Keep the first whole line of paragraphs and lists in place when their scroll area changes its size or layout. Name the heading that scrolls with the text in some layouts only, and dispose it when the item changes. |
| `TechnicalDetails` | Keep a program's own output for a failure the person did not cause behind a closed toggle, in monospace. Place it after the view's recovery actions; a refusal written for the person stays visible instead. |
| `tokenizeSource` | Split Go source into lines of comment, string, number, keyword, and identifier tokens with their byte columns. |
| `patchLines` | Read unified diff text, a whole patch or one file's hunks, into `SourceCode` lines with each line's role. Lines inside a hunk are read by the hunk header's line counts, never by their text, so an added line that reads `+++ b/x` keeps its mark and no hunk line is taken for a file header. |
| `Ledger`, `LedgerRow`, `RowRequest`, `RowRequestLegend`, `DesignNoteCloseGuard`, `UnbackedSendGuard`, `DesignNoteEditorScope`, `DesignNoteSwitchSlot`, `DesignNoteTarget`, `focusDesignNoteControl`, `useDesignNoteReveal`, `useMountedDesignNoteEditor` | List design items inside an elevated card and open an inline correction request directly beneath a row. A row offers the request icon, named "Request a change to" its subject; `RowRequestLegend` names that icon in words once, above the first list in a view that offers it. `DesignNoteCloseGuard` guards closing or switching away from an inline note or modal question whose visible words or unconfirmed in-tab copies are not saved in browser storage, offering Keep editing, Copy text, and Close/Switch without saving or Close/Switch and discard. `UnbackedSendGuard` asks the person to Cancel (safe default) or Send anyway when browser storage refuses to save a submission locally before sending. `DesignNoteEditorScope`, `DesignNoteSwitchSlot`, `DesignNoteTarget`, `useDesignNoteReveal`, `useMountedDesignNoteEditor`, and `focusDesignNoteControl` track the active mounted `RowRequest` refs and committed destination switch-slot proof by note key, coordinate owner-driven target resolution and unavailability reporting, and scroll editors or guard actions above the Agents bar/panel before focusing without global DOM selectors. |
| `DiscardButton`, `DiscardedNotice`, `useDiscardUndo`, `DiscardedDraft`, `DiscardUndo` | Discard a draft in one press and let the person undo it. The part of the page that stays calls `useDiscardUndo`, passes the result to each `DiscardButton`, and shows one `DiscardedNotice`. The notice takes focus and hands it to the restored draft. The next discard, new input in the same editor, and leaving the view end the offer. Name everything the draft depends on in the `place` you pass, such as the proposal's revision, because the page can move to a newer one by itself. Undo never replaces a newer draft. It then offers the discarded words to copy. `arch_check.mjs` refuses a discard label on any other button and lists the exceptions. |
| `EarlierCorrectionDrafts` | Show saved correction text and off-view unconfirmed sends from an earlier version, unknown row, or positively terminal replacement so the person can copy them or explicitly delete obsolete saved copies without automatic pruning or replay. |
| `SavedVerificationReply` | Let the person recover the original words and attachments of a reply beside its failed check, or confirm discarding the draft. Build and Evidence use the same read-only controls. |
| `QuestionCard`, `QuestionDraft` | Present choices with their effects and collect an answer. |
| `FlowTimeline`, `FlowStepLane`, `PillSwitch` | Present a causal flow timeline, a horizontal event-storming flow lane, or an accessible pill toggle group. |
| `FlowActions` | Show the actions and declared work destinations on a step in Flows and Walk. Open the exact contract and restore the step's reading position on return. |
| `WorkspaceStage`, `StageLead`, `StageRail`, `StageLayout`, `useNarrowViewport` | Frame solo, two-column lead-and-rail, and wide overview pages on one responsive grid, with stage-aligned top banners, and one shared mobile-breakpoint hook (`max-width: 900px`). |
| `resetWorkspaceScroll` | Return the page and stage to the top when navigation opens a new reading scope, and clear the position kept by Agents. |
| `NeedsYouTray`, `NeedsYouTrayProps`, `ArrivalToast`, `ArrivalToastProps` | Render the top-bar `Needs you` anchored popover tray and 7 s auto-tucking arrival toast for inbound attention with silent server-owned `Dismiss` and pre-bound `Reply` without shifting layout. |
| `usePresence`, `PresenceState`, `isNarrowEditableFocused` | Keep animated floating overlays mounted through their CSS exit transitions before unmounting (`{ mounted: boolean; state: "open" \| "closing" }`), unmounting immediately when `prefers-reduced-motion` reduces animations to `0ms`, and detect phone-width editable focus so floating toasts never occlude active drafting. |
| `AgentsBox`, `AgentsBeacon`, `ActivityDetails`, `ActivityPanelAction`, `ActivityPanelCard`, `ActivityPanelRole`, `ActivityPanelRow` | Show observed work in the Agents box, the one entry to the closed Agents panel, and in the Activity tab, with recovery actions and links to Project channel. |
| `useCheckSettling` | Animate a mounted check once when it first becomes complete. |
| `motionDuration` | Read a computed CSS duration token in milliseconds for Web Animations. |
| `animateLiveLayout`, `finishLiveLayout` | Move existing rows together and reveal a new item after its space clears. Settle the movement before focusing a row. |
| `RoleAvatar`, `renderProseWithMentions` | Render role identity and display Project channel prose. |
| `DesignDiagram`, `AgreedDiagramExport` | Fit a named scope with Model and download the chosen view. Agreed diagrams use the saved revision and view key. |
| `DesignStudioHeader`, `DesignStudioHeaderProps`, `DesignStudioTab` | Render the unified non-morphing header and tab bar shared across a change's Design Overview, Architecture, Contracts, Goa source, Design doc, and Before-and-after views. |
| `TerminalPane` | Attach to a role's terminal. Keep browser Copy, focused OSC 52 writes, manual recovery for a refused Cmd+C or Ctrl+Shift+C on selected text, and a keyboard exit. |
| `ProgressChecklist` | Show the steps for the person’s selected work and mark its current step. |
| `BuildScopeCard` | Link to the saved agreements in the displayed build from Build and Validate. |
| `WorkspaceBar`, `ChangeHeader`, `WorkspaceLink` | Show the invariant global project bar, render the change-scoped Discover–Validate stepper beneath it, and move to an addressed view. |
| `BuildStatusTone` | Say how the bar's build status reads: `progress` while the build moves without the person, `attention` when the person must act, `failed` when a check failed and no repair has started. |

When Back reopens Design, `returningProposalLink` identifies the case the
reader left. Select that case before restoring its focus and scroll position.

A `DetailPane` with a reading header keeps Back, Close and any related
evidence link such as **Full check log** visible while the evidence scrolls.
Back restores the parent's reading position and opener. When the pane closes,
focus returns to its opening control or to the heading of a pane still open
underneath. When neither is available, the caller can pass `fallbackFocusTo`,
such as a ref to the heading of the repository card whose check output the
person opened.
The pane preserves focus the person moved elsewhere.

A side pane uses a sheet when the window cannot fit the
480-pixel reader, its 24-pixel gutter, and a 320-pixel workspace. The top
bar and any available Agents controls stay in reach when a sheet covers
the stage. On a phone the reader and open Agents panel take turns. All agents
shows Activity. The named Back control and closing Agents return to the same
reader and focus its heading. Pass `sourcePositionKey` when the pane body
scrolls a single source file or comparison whose text should stay in view
during resizing.
Keep this key tied to the exact file, version and view.

Run the build to enforce these boundaries and regenerate the embedded page.

In tests that inspect live DOM nodes, never pass a DOM node or query result
directly to `assert.equal` or `assert.notEqual` (even against `null` or
`undefined`): Node's failure formatter traverses live JSDOM and React fiber
trees, consuming gigabytes of RAM and concealing the failure. Assert a boolean
comparison instead (`assert.equal(el === expected, true, ...)` or
`assert.equal(el === null, true, ...)` / `assert.equal(btn === undefined, true, ...)`),
with a message that names the expected behavior.
When a simulated controller call or hand-swapped snapshot could hide a wiring
or lifecycle defect, test the flow through the rendered component's live
callback and real state reader—covering the user action, the actual saved or
observed state, and recovery on return (for example, switching to another
commit and back clears a transient error instead of replaying it on return).

For a journey change, check the rendered widescreen, desktop, and phone layouts
in both themes. Inspect each final screen at reading size before hovering.
Check which actions are recognizable, how real values read in headings, and
whether source and its heading are legible together. Repeat in sibling views
that compose the same controls or content. For keyboard focus, compare the
rendered outline with adjacent pixels in both themes, including when an action
is pending. Opacity on the control or its parent can fade the outline. Then use
the tagged browser test to check focus, navigation, and session recovery.

Reuse the repository's browser harnesses instead of inventing ad-hoc page
shells. Any browser check or capture must fail on unexpected requests or
unexpected error notices, and verify that rendered contents fit inside their
containers and viewport at reading size—even when the page itself does not
scroll sideways—while allowing intended scrollable regions.

For a recovery instruction or rendered recovery action in an alert, tray, or
banner, compare the requested values with the starting state, then follow the
instruction through to the next usable action on the same saved work. For
example, branch and commit advice must prompt a change the user can make from
their current checkout, and a recovery link must not steer the person into a
disabled control or guaranteed refusal. Add one focused proof per distinct
recovery behavior across sibling views by extending its owning test, without
adding redundant per-link journey tests or dropping tests of legitimate
refusals.
