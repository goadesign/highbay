// Browser features share these primitives, page frames, and domain displays.
export {
  Alert, Badge, Button, Checkbox, ExternalBranchRecoveryLink, FileInput, LinkButton, RECONNECTING_NOTICE, Textarea, TextInput,
  type ActionAvailability,
} from "./primitives";
export { CopyRecoveryDialog, CopyRecoveryText, canFocusCopyRecovery, writeClipboardText } from "./clipboard-recovery";
export { RetryReadButton, UnreadableState } from "./unreadable-state";
export { WorkspaceReloadContext, WorkspaceWriteButton, workspaceWriteAvailability } from "./workspace-recovery";
export { Select, type SelectOption } from "./select";
export { useOpenListOrder } from "./open-list-order";
export { isVisibleTarget, useFocusOnRemoval } from "./focus-on-removal";
export { DropdownItem, DropdownMenu } from "./dropdown";
export { Dock, DockTabActive } from "./dock";
export { agentsWaiting, claimAgentsSlot, useAgentsWaiting, waitingDetailReturnFocus } from "./pane-slot";
export { EditorSuggestions, Popover } from "./popover";
export { preservePaneSource } from "./pane-text-reading";
export { AgentChoiceFields, AgentDiscoveryNotice, CheckInstalledAgentsButton, LaunchChoicesBox, LaunchOptionsNotice } from "./launch-choices";
export { renderMessageMarkdown } from "./message-markdown";
export { ProjectChannelAudience } from "./project-channel-audience";
export { MessageReplyUnconfirmed } from "./message-reply-unconfirmed";
export { headingIDs, resolveDocumentSection } from "./document-sections";
export {
  documentReadingPlace, isReturningToDesignReading, restoreDocumentReadingPlace,
  restoreWorkReadingPlace, returningFlowLink, returningOverviewRevision, returningProposalLink, setDocumentReadingReturn,
} from "./document-reading-place";
export { DesignCheckLocation, type DocumentEdits } from "./design-check-location";
export { DesignMarkdown, createDesignMarkdownResolvers } from "./design-markdown";
export { SplitPane } from "./split-pane";
export {
  DesignNoteCloseGuard, DesignNoteEditorScope, DesignNoteSwitchSlot, Ledger, LedgerRow, QuestionCard,
  RowRequest, RowRequestLegend, UnbackedSendGuard, focusDesignNoteControl, useDesignNoteReveal, useMountedDesignNoteEditor,
  type DesignNoteTarget, type QuestionDraft,
} from "./design-review";
export { DiscardButton, DiscardedNotice, useDiscardUndo, type DiscardedDraft, type DiscardUndo } from "./discarded-draft";
export { EarlierCorrectionDrafts } from "./earlier-correction-drafts";
export { SavedVerificationReply } from "./saved-verification-reply";
export { AgreedDiagramExportContext, type AgreedDiagramExport } from "./agreed-diagram-export";
export { DesignDiagram } from "./design-diagram";
export { DesignStudioHeader, type DesignStudioHeaderProps, type DesignStudioTab } from "./design-studio-header";
export { FlowStepLane } from "./flow-lane";
export { FlowActions } from "./flow-actions";
export { FlowTimeline, PillSwitch } from "./flow-timeline";
export { Icon } from "./icon";
export { ModalDialog, isBehindDialog } from "./dialog";
export { DetailPane, type DetailPanePlace, type DetailPaneProps } from "./detail-pane";
export { SourceCode } from "./source-code";
export { ServiceImportSource } from "./service-import-source";
export { FileComparison, FileVersion } from "./file-text";
export {
  FileReviewPager, FileReviewRows, FileReviewTabs, FileReviewVersions,
  type FileReviewEntry, type FileReviewTab,
} from "./file-review";
export { CheckLogText } from "./check-log-text";
export { TechnicalDetails } from "./technical-details";
export { patchLines } from "./patch-lines";
export { tokenizeSource } from "./source-text";
export {
  StageLead, StageRail, WorkspaceStage, resetWorkspaceScroll, useNarrowViewport, type StageLayout,
} from "./stage";
export {
  ArrivalToast, NeedsYouTray,
  type ArrivalToastProps, type NeedsYouTrayProps,
} from "./attention";
export {
  animateLiveLayout, finishLiveLayout, isNarrowEditableFocused, motionDuration,
  useCheckSettling, usePresence, type PresenceState,
} from "./motion";
export {
  RoleAvatar,
  renderProseWithMentions,
} from "./team-activity";
export { TerminalPane } from "./terminal";
export { ProgressChecklist } from "./progress-checklist";
export { BuildScopeCard } from "./build-scope-card";
export { ChangeHeader, WorkspaceBar, WorkspaceLink } from "./workspace-bar";
export type { BuildStatusTone } from "./workspace-bar";

export {
  ActivityDetails, AgentsBox, type ActivityPanelAction, type AgentsBeacon, type ActivityPanelCard, type ActivityPanelRole, type ActivityPanelRow,
} from "./activity-panel";
