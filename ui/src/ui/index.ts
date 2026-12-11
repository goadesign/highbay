// Browser features share these primitives, page frames, and domain displays.
export { Alert, Badge, Button, Checkbox, FileInput, LinkButton, Textarea, TextInput } from "./primitives";
export { Select, type SelectOption } from "./select";
export { DropdownItem, DropdownMenu } from "./dropdown";
export { Dock, DockTabActive } from "./dock";
export { Popover } from "./popover";
export { AgentChoiceFields, LaunchChoicesBox } from "./launch-choices";
export { renderMessageMarkdown } from "./message-markdown";
export { DesignMarkdown, createDesignMarkdownResolvers } from "./design-markdown";
export { SplitPane } from "./split-pane";
export { Ledger, LedgerRow, QuestionCard, RowRequest, Stage, type QuestionDraft } from "./design-review";
export { DesignDiagram, type AgreedDiagramExport } from "./design-diagram";
export { DesignStudioHeader, type DesignStudioHeaderProps, type DesignStudioTab } from "./design-studio-header";
export { FlowStepLane } from "./flow-lane";
export { FlowTimeline, PillSwitch } from "./flow-timeline";
export { Icon } from "./icon";
export { ModalDialog } from "./dialog";
export {
  StageBannerProvider, StageLead, StageRail, WorkspaceStage, useNarrowViewport, type StageLayout,
} from "./stage";
export {
  AgentWorkCard, RoleLiveWorkBody, StageLiveRegion, resolveRoleLiveWork, resolveScopedRoleLiveWork,
  roleMatchesChangeScope, stageWorkRoleHandles, useCalmNow, type RoleLiveWork,
} from "./agent-work-card";
export {
  ArrivalToast, NeedsYouTray,
  type ArrivalToastProps, type NeedsYouTrayProps,
} from "./attention";
export { isNarrowEditableFocused, useCheckSettling, usePresence, type PresenceState } from "./motion";
export {
  LiveTeamCard,
  RoleAvatar,
  StageAttentionBanner,
  renderProseWithMentions,
  summarizeWorkingRoles,
} from "./team-activity";
export { TerminalPane } from "./terminal";
export { ChangeHeader, WorkspaceBar, WorkspaceLink } from "./workspace-bar";
