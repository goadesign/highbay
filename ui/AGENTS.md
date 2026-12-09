# Highbay browser workspace

Keep the existing journey, keyboard behavior, and visual layout when changing
shared code. A person should discover the next available action from the work
on screen. Remove a label that only repeats its button, placeholder, or stage.
Name the action that restores an unavailable capability.

Give a first-use screen one instruction for what to enter and use wording
that works before Highbay knows the system's name. Let the next action
identify whose turn it is. Report a quiet result only where the person
opened a view expecting that result.

## Source ownership

- `src/types.ts` is generated from the Goa HTTP contract. Use `src/transport.ts`
  for requests so the workspace sends and validates the generated shapes.
- The build checks `src/model-viewer/` against the Model version in `go.mod`.
  When changing that pin, use the pinned `mdl viewer-bundle` to refresh these
  files. Use the shared diagram component to draw diagrams.
- `src/domain/` owns shared product names, addresses, and file transformations.
  `src/ui/` owns controls, page frames, and shared domain primitives.
  `src/features/` composes them for individual journeys. Combine different
  features in `src/app.tsx` and its root `src/workspace-*.ts(x)` controllers,
  keeping every handwritten TypeScript module under 1,000 lines.
- Remove directories that only wrap another directory in `src/`. Use
  `highbay-workspace-` for the workspace page's root, status, and view IDs.
- All CSS lives in `src/styles/`, split by layer and surface (`reset.css`,
  `tokens.css`, `primitives.css`, `controls.css`, `review.css`, `diagram.css`,
  `frame.css`, `overview.css`, `walk.css`, `delivery.css`, `verdict.css`,
  `team.css`, `models.css`), with each stylesheet kept under 750 lines and imported with an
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
| `Badge`, `Alert` | Display an observed status or group a message with a recovery step. |
| `FileInput`, `Textarea` | Keep native file selection and themed multiline editing. |
| `Checkbox`, `TextInput` | Choose a labeled boolean or single-line text setting with themed controls. |
| `Select`, `SelectOption` | Choose one option from a themed Radix combobox list. |
| `DropdownMenu`, `DropdownItem` | Open a set of actions with keyboard navigation and focus return. |
| `Dock` | Open a tabbed companion view below the workspace bar. |
| `Popover` | Open a small set of choices beside their action. |
| `AgentChoiceFields`, `LaunchChoicesBox` | Show installed agent capabilities and the choices for a role's next launch. |
| `renderMessageMarkdown` | Render a channel message and copyable code blocks as React elements. |
| `Icon` | Add a decorative shape to an already named control. |
| `ModalDialog` | Open a centered dialog or right-hand side sheet using the browser's modal behavior. |
| `Stage` | Show where the Architect is in the design. |
| `Ledger`, `LedgerRow`, `RowRequest` | List design items inside an elevated card and open an inline correction request directly beneath a row. |
| `QuestionCard`, `QuestionDraft` | Present choices with their effects and collect an answer. |
| `FlowTimeline`, `FlowStepLane`, `PillSwitch` | Present a causal flow timeline, a horizontal event-storming flow lane, or an accessible pill toggle group. |
| `WorkspaceStage`, `StageBannerProvider`, `StageLead`, `StageRail`, `StageLayout` | Frame solo, two-column lead-and-rail, and wide overview pages on one responsive grid, with stage-aligned top banners. |
| `RoleAvatar`, `AgentMessageCallout`, `LiveTeamCard`, `renderProseWithMentions`, `summarizeWorkingRoles` | Display team role avatars, unanswered `@You` stage callouts, newest-first expandable channel activity, and working heartbeats. |
| `DesignDiagram`, `AgreedDiagramExport` | Fit a named scope with Model and download the chosen view. Agreed diagrams use the saved revision and view key. |
| `TerminalPane` | Attach to a role's existing terminal with focused `OSC 52` + copy-shortcut clipboard writes and an explicit keyboard exit. |
| `WorkspaceBar`, `WorkspaceLink` | Show the current project and move to an addressed view. |

Run the build to enforce these boundaries and regenerate the embedded page.
For a journey change, check the rendered widescreen, desktop, and phone layouts
in both themes. Use the tagged browser test for focus, navigation, and session
recovery.
