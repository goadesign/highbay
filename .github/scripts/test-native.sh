#!/usr/bin/env bash
# Run the native process and filesystem contracts on integration PRs and pushes.
# The complete native test groups run nightly and on manual native runs.
set -euo pipefail
exec </dev/null

group=${1-all}
if [ "$#" -gt 1 ] || [[ ! "$group" =~ ^(all|resources|server|cli)$ ]]; then
  echo 'usage: test-native.sh [all|resources|server|cli]' >&2
  exit 1
fi
repository=$(cd "$(dirname "$0")/../.." && pwd)
cd "$repository"

# Run each block in its named group and include every block in a local full run.
run_group() {
  local owner=$1
  shift
  if [ "$group" = all ] || [ "$group" = "$owner" ]; then
    "$@"
  fi
}

# Use the shared race policy and emit Go's selection and results for each batch.
run_tests() {
  local pattern=$1
  shift
  bash "$repository/.github/scripts/go-test.sh" -vet=all -count=1 -timeout 20m -json \
    -run "$pattern" -- "$@" </dev/null
}

# Require a named test across the full resource packages.
run_packages() {
  run_tests . "$@" | go run "$repository/.github/scripts/testcheck/main.go"
}

# Each exact native selection must appear in the same run's test events.
run_selected() {
  local package=$1
  shift
  local names
  names=$(IFS='|'; printf '%s' "$*")
  run_tests "^($names)$" "$package" | go run "$repository/.github/scripts/testcheck/main.go" "$@"
}

# These complete resource owners exercise Darwin syscalls, executable files,
# process groups, signals, descriptor paths, atomic rename and private storage.
run_group resources run_packages \
  ./internal/abspath \
  ./internal/renameat \
  ./internal/procgroup \
  ./internal/selfexe \
  ./internal/genpublish \
  ./internal/traceview \
  ./internal/verifyrun \
  ./verify/candidate \
  ./verify/suite

# Descriptor-relative copy/publication, aliases, locks, durability and live/helper lifetime.
run_group server run_selected ./internal/controlplane \
  TestOpenEntryHandlesRegularFileDirectorySymlinkAndFIFO \
  TestCopyGrantExcludesProtectedDirectoryAliases \
  TestCopyEntryDecidesProtectedAliasWhenItOpensTheEntry \
  TestCopyGrantCopiesLiveTree \
  TestCopyGrantWorkspaceInsideMonorepo \
  TestCopyEntryReportsVanishedEntry \
  TestCopyGrantStopsWhenTheOperationEnds \
  TestCopyGrantRefusesAReplacedNestedWorkspace \
  TestCopyGrantTreatsSymlinkedGoModAsAModule \
  TestCheckBindingAcceptsOtherSpellingsThroughTheStartupPipeline \
  TestPublishManifest \
  TestPublishManifestRefusesLiveSymlinkAndKeepsItsTarget \
  TestPublishManifestWritesThroughTheHeldGrant \
  TestPublishManifestWritesThroughTheVerifiedNestedWorkspace \
  TestOpenLiveUsesTheSourceRootsAcceptedAtStartup \
  TestOpenLiveRefusesAWorkspaceReparentedBeforeBinding \
  TestPublishManifestRefusesWhileAnotherWriterHoldsTheDirectory \
  TestPublishManifestRefusesALinkedGoModInTheCopy \
  TestPublishManifestsReportsAWrittenFileWhoseSyncFailed \
  TestPublishManifestsStopsBeforeEachFileOnceCanceled \
  TestNewRejectsAliasedWorkspaceStorage \
  TestInitProjectAcceptsAnotherSpellingOfTheWorkspace \
  TestBoundControlPlaneDefaultEvaluatorAndGeneratorIgnoreWorkspaceTMPDIRAndCleanOwnWork \
  TestNewAndInitProjectNormalizeSymlinkBeforeParentPaths \
  TestSyncDirTreeFDFollowedByRemoveOwnedStagingDirAndFailedWALCleanup \
  TestNewAndInitProjectPreserveSignificantPathWhitespace \
  TestNewProtectsMonorepoAndPreservesValidLayouts \
  TestWorkspaceWALReconciliationStates \
  TestBuildDesignDoesNotWriteThroughHardLinks \
  TestBuildDesignRefusesLinksAndNestedModules \
  TestStagingDoesNotFollowLinks \
  TestCardStoreCloseReleasesDuplicatedLock \
  TestDesignVersionRefusesLinks \
  TestDesignVersionAndRecordFIFOStaging \
  TestDraftTakeWaitsForDirectoryDurability \
  TestAFailedStopKeepsTheOwnerAndStartsNoOtherTarget \
  TestAStartThatFailsBeforeReadyAndCannotBeCleanedUpKeepsItsOwner \
  TestGetLiveTargetShowsATargetNotConfirmedStopped \
  TestLiveTargetAppliesDraftsThroughTheGeneratedContract \
  TestLiveTargetThatEndsIsUnboundAndCleanedUp \
  TestLiveTargetReplacementNeverReachesTwoTargets \
  TestCloseEndsAStartInProgressAndRefusesLaterStarts \
  TestAStartThatTimesOutSaysSo \
  TestCheckHelperFinishesTheOperationWhenItsServerIsKilled \
  TestCheckRecoversOnlyItsIdleScratch \
  TestCheckReclaimsScratchWhenTheHelperExitsBeforeStarting \
  TestCheckLaunchFailureUnlocksBeforeAnInheritedDescriptorCloses

# Project process start/attach/stop, signal survival, private paths and native command launch.
run_group cli run_selected ./cmd/highbay \
  TestCommandErrorsNeverIncludeArguments \
  TestConfigureServeWorkspaceBindsTheNamedProject \
  TestConfigureServeWorkspaceKeepsHistoryAcrossSpellingsOfTheWorkspace \
  TestDefaultOperatorRootDeterministicAndPermissionValidation \
  TestDownCLIUsageAndDeletedProjectDirectory \
  TestDownContinuesAcrossProjectsAndWithholdsSharedStopOnDamagedProject \
  TestDownPreservesExpiredStateWhenTerminalCleanupFails \
  TestDownSweepErrorDoesNotReportSuccess \
  TestDownSweepsExpiredProjectState \
  TestInitConsidersTheCompleteLocationBeforeSelecting \
  TestInitUsesTemporaryStorageOnTheDestinationDevice \
  TestLeftoverLiveFoldersAreNamedAndKept \
  TestLocalWorkSkipsDirectoriesWithoutRequiredPermissions \
  TestLocalWorkStaysOutsideStartupAndTargets \
  TestManagementConnectionIsLocalAndProxyFree \
  TestMissingBrowserOpenerFailsBeforeProjectCreation \
  TestPrintedLinkNeedsNoOpener \
  TestPrintedProjectLinksStartsAndReattaches \
  TestPreviewAndDiffRemoveTheirWorkspaceWhenEvaluationFails \
  TestProjectListenerRevokesBeforeClose \
  TestProjectSettingsRejectsWorkspaceAndRepositoryPaths \
  TestProjectStartLeavesLiveTerminalUnread \
  TestProjectStartPortTakeoverRemovesOnlyFailedTerminal \
  TestProjectStartPreflightPrecedesState \
  TestProjectStartRefusesTakenPortAndHeldUnansweringStore \
  TestProjectStartSerializesAndRecovers \
  TestProjectStartShowsEndedServerOutput \
  TestProjectStartThatAnswersReadsNothing \
  TestProjectTerminalLookupUsesOnlyInjectedProgram \
  TestProtectedDirectoryRejectsCaseAliases \
  TestProtectedDirectoryRejectsWorkspaceAliases \
  TestReadModuleSnapshotConfinesReadsToOpenedRoot \
  TestReadModuleSnapshotReadsOnlyTheModulesOwnRegularFiles \
  TestReadModuleSnapshotRejectsSymbolicLinks \
  TestReadProjectTerminalArguments \
  TestReleaseTargetLoadsTheNamedReport \
  TestReleaseTargetMeasuresStagedBinaries \
  TestReleaseTargetRefusesNonRegularFiles \
  TestRunInitKeepsFailedLogsOutsideTheWorkspace \
  TestRuntimeRootsAreIndependent \
  TestServeEntryRemovesProviderFamiliesAndKeepsHerdrsCopy \
  TestServeOptionsBindsTheCheckHelperOnEveryServePath \
  TestServeOptionsStartLiveTargetsWithoutAModel \
  TestServeProcessKeepsProviderValuesOutOfItsOutputAndFiles \
  TestServeProposesWithoutAModelAndConfigureModelSwitchesTheLiveTargetModel \
  TestServeReadsOnlyItsStateFolder \
  TestServeWithdrawsRunningBeforeStoreRelease \
  TestServerTeamDependenciesResolveOnOperation \
  TestSharedServerOwnershipRefinementResourcesAndLockReleaseAcrossRestarts \
  TestSharedServerSignalExitAndDetachedVerificationSurvival \
  TestTakenPortNamesHolderAndStep \
  TestUnusableOperatorFolderNamesStep \
  TestUpdateRunsTheReleaseItChecked \
  TestWorkspaceCaseAliasAdmission \
  TestWorkspaceGitAdmission \
  TestCheckGoToolchainKeepsDeveloperCaches

# Stored physical paths, private ownership/mode, start locks and roster folder identity.
run_group server run_selected ./internal/project \
  TestBrokenStateNamesPathAndStep \
  TestInitializeNamesClosedStateFolder \
  TestInspectProjectsAndTeamName \
  TestNewProjectAvoidsPortsOtherProjectsSaved \
  TestOpenServesOnlyTheNamedProjectState \
  TestReopeningProjectResetsAbsence \
  TestStartLockChecksThePublishedInode \
  TestSweepRemovedProjects \
  TestSweepRemovedProjectsFinishesRetiredState \
  TestSweepRemovedProjectsPreservesUnknownTargets \
  TestWorkspaceMountAvailability

# Repository/worktree path confinement and the owned command/output boundary.
run_group server run_selected ./internal/verify \
  TestCheckoutRecordsTheExactCommitInEitherObjectFormat \
  TestPrepareBuildsExplicitModulesWithGoWorkOff \
  TestPrepareBuildFetchesModulesWhateverGitEnvironmentItInherits \
  TestProcessDiagnosticsStayPrivate \
  TestResolveInsideFollowsLinksAndStaysInside \
  TestRunChecksOutOnlyThePlansRepositoryWhateverGitEnvironmentItInherits \
  TestRunClonesARemoteRepositoryThroughTheUsersGitSettings \
  TestRunRefusesACommittedModuleLinkOutsideTheCheckout \
  TestWorkspaceBoundaryRootsAndEnclosingWorktreeRoot \
  TestWorkspaceBoundaryRootsPreservesCancellation

# Protected staging, directory identity/permissions and process-safe cleanup.
run_group cli run_selected ./internal/scaffold \
  TestInitKeepsStagingWhenProcessesMayStillRun \
  TestInitLeavesNothingWhenAStepFails \
  TestInitNeverReplacesADirectoryCreatedMeanwhile \
  TestInitNeverReplacesAnEmptyDirectoryFileOrLink \
  TestInitPublishesTheBuiltTreeFromProtectedStorage \
  TestInitPublishesUnderAWriteSearchOnlyParent \
  TestInitRefusesAnExistingDirectory \
  TestInitRejectsCaseAliasedWorkspaceStaging \
  TestInitRejectsWorkspaceStaging \
  TestInitStopsAndCleansUpWhenCanceled \
  TestRunCommandOverridesBothTemporaryDirectories
