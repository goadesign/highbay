#!/usr/bin/env bash
# Execute one complementary full-root group on either native CI platform.
# go-test.sh remains the sole owner of race instrumentation.
set -euo pipefail
exec </dev/null

if [ "$#" -ne 1 ]; then
  echo 'usage: test-root.sh group' >&2
  exit 1
fi
cd "$(cd "$(dirname "$0")/../.." && pwd)"

pages='^TestViewsPage'
first_controlplane='^Test(GenerateCodeRequestRejectsLegacyTarget|ProjectCompilerCacheOutlivesEvaluators|StudioSliceGenerateCodeRefreshesExternalMocksOnly|CheckProjectLifecycle|UpdateDependenciesLifecycle|BuilderCopyCheckPublishesOnlyInItsCopy|BuilderCopyCheckTurnCoversCleanup|BuilderCheckVerdictStaysWithTheCheckedBuild|CheckOperationsRecoveryAndRetainedOwner|CheckOperationsConcurrentIsolation|CheckHelperFinishesTheOperationWhenItsServerIsKilled|OwnerRecordIsWrittenBeforeEachStep|CanceledCreateIsAnsweredAndItsContainerRemoved|CheckHelperSpansJoinTheServerTrace|UnansweredCreateKeepsItsPendingRecord|ModuleDownloadKeepsDiagnosticsOutOfSpans|CheckHelperWithoutASpecMakesNoDockerCall|ConfirmRemovedNeedsAListingThatShowsItGone|MergeChangeRollsBackSecondGitFailure|MergeChangeRefusesGitAttributeCommandsBeforeReadingTheWorktree|StudioBuildSmallChangeTesterOnlyAndZeroDiffRefusal|StudioDecisionStateMachineAndStaleRefreshBanner|MergedBuildReplayStartsFresh|StudioRepositoryHeadAndBaselineLayoutWrite|OlderPassedRunCanEstablishMerged|StudioBuildFiveServicesFourWorkersBaseGenAndRecovery|OneBuildPassRemainsReadableAfterItsBranchMovesOrDisappears|StudioStarterPlanMultiBinaryAndContractGate|StudioSnapshotChangesAcrossLifecycle|BuildAndTeamStartSurfaceBoundedPolicyRefusal)$'
first_compiler='^Test(CheckJudgesTheWorkingCopy|EvaluationAndGenerationUseTheExplicitParent)$'
first_cli='^TestGenKeepsTheStoryTablesTests$'
run=.
skip=
packages=()
case "$1" in
  pages)
    run=$pages
    packages=(./internal/controlplane)
    ;;
  controlplane-first)
    run=$first_controlplane
    packages=(./internal/controlplane)
    ;;
  controlplane-remaining)
    skip="$pages|$first_controlplane"
    packages=(./internal/controlplane)
    ;;
  compiler-first)
    run=$first_compiler
    packages=(./internal/testwriter ./internal/designeval)
    ;;
  testwriter-remaining)
    skip=$first_compiler
    packages=(./internal/testwriter)
    ;;
  designeval)
    skip=$first_compiler
    packages=(./internal/designeval)
    ;;
  cli-first)
    run=$first_cli
    packages=(./cmd/highbay)
    ;;
  cli-remaining)
    skip=$first_cli
    packages=(./cmd/highbay)
    ;;
  other-plain|other-concurrency)
    # These independent owners remove the old plain-then-race job barrier.
    # All other packages, including newly added and testless packages, retain
    # one owner. The wrapper still decides whether a listed owner has tests.
    listed=$(go list ./...)
    while IFS= read -r package; do
      case "$package" in
        github.com/goadesign/highbay/internal/controlplane|github.com/goadesign/highbay/internal/designeval|github.com/goadesign/highbay/internal/testwriter|github.com/goadesign/highbay/cmd/highbay)
          continue
          ;;
      esac
      if grep -Fxq -- "$package" .github/race-packages.txt; then
        [ "$1" = other-concurrency ] || continue
      else
        [ "$1" = other-plain ] || continue
      fi
      packages+=("$package")
    done <<< "$listed"
    ;;
  *)
    echo "Unknown root group: $1" >&2
    exit 1
    ;;
esac

exec bash .github/scripts/go-test.sh -vet=all -count=1 -timeout 20m -json \
  -run "$run" -skip "$skip" -- "${packages[@]}"
