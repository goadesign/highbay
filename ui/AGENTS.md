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
  `src/ui/` owns controls and layout primitives. `src/features/` composes them
  for individual journeys. Combine different features in `src/app.tsx`.
- Remove directories that only wrap another directory in `src/`. Use
  `highbay-workspace-` for the workspace page's root, status, and view IDs.
- All CSS lives in `src/styles/`. Define colors in `tokens.css`, and select a
  palette with the browser theme or `data-theme`. Use the ordered layers in
  `index.css`. Give each control one static class and express variants with
  typed attributes such as `data-variant` and `aria-selected`.
- Use the kit for native controls, Radix widgets, and xterm. Give a control its
  variant through props. Keep layout classes on the enclosing HTML element.

## Shared controls

| Export | Use |
| --- | --- |
| `Button`, `LinkButton` | Advance a task or open a view from a text action. |
| `Badge`, `Alert` | Display an observed status or group a message with a recovery step. |
| `FileInput`, `Textarea` | Keep native file selection and multiline editing. |
| `Checkbox`, `Select`, `TextInput` | Choose a labeled setting with native browser controls. |
| `DropdownMenu`, `DropdownItem` | Open a set of actions with keyboard navigation and focus return. |
| `Dock` | Open a tabbed companion view below the workspace bar. |
| `Popover` | Open a small set of choices beside their action. |
| `AgentChoiceFields`, `LaunchChoicesBox` | Show installed agent capabilities and the choices for a role's next launch. |
| `renderMessageMarkdown` | Render a channel message and copyable code blocks as React elements. |
| `Icon` | Add a decorative shape to an already named control. |
| `ModalDialog` | Open a dialog using the browser's modal behavior. |
| `Stage` | Show where the Architect is in the design. |
| `Ledger`, `LedgerRow` | List design items and give each correction its own subject. |
| `QuestionCard`, `QuestionDraft` | Present choices with their effects and collect an answer. |
| `DesignDiagram`, `AgreedDiagramExport` | Fit a named scope with Model and download the chosen view. Agreed diagrams use the saved revision and view key. |
| `TerminalPane` | Attach to a role's existing terminal using a fresh ticket and an explicit keyboard exit. |
| `WorkspaceBar`, `WorkspaceLink` | Show the current project and move to an addressed view. |

Run the build to enforce these boundaries and regenerate the embedded page.
For a journey change, check the rendered desktop and phone layouts in both
themes. Use the tagged browser test for focus, navigation, and session recovery.
