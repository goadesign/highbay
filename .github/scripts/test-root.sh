#!/usr/bin/env bash
# Execute one complementary full-root group on either native CI platform.
# go-test.sh remains the sole owner of race instrumentation.
set -euo pipefail
exec </dev/null

cd "$(cd "$(dirname "$0")/../.." && pwd)"

pages='^TestViewsPage'
first_controlplane='^Test(StudioSliceGenerateCodeRefreshesExternalMocksOnly|CheckProjectLifecycle|UpdateDependenciesLifecycle|BuilderCopyCheckPublishesOnlyInItsCopy|BuilderCopyCheckTurnCoversCleanup|BuilderCheckVerdictStaysWithTheCheckedBuild|CheckOperationsConcurrentIsolation|CheckHelperFinishesTheOperationWhenItsServerIsKilled|CheckHelperSpansJoinTheServerTrace|CheckHelperWithoutASpecStartsNoGoCommand|NativeCheckRequiresDeclaredTool|ModuleDownloadKeepsDiagnosticsOutOfSpans|MergeChangeRollsBackSecondGitFailure|MergeChangeRefusesGitAttributeCommandsBeforeReadingTheWorktree|StudioBuildFiveServicesFourWorkersBaseGenAndRecovery|StudioStarterPlanMultiBinaryAndContractGate)$'
parallel_controlplane='^Test(GenerateCodeRequestRejectsLegacyTarget|ProjectCompilerCacheOutlivesEvaluators|StudioBuildTesterOnlyResumeAndZeroDiffRefusal|StudioBuildSmallChangeExistingSuiteAndSuccessorFlow|StudioDecisionStateMachineAndStaleRefreshBanner|MergedBuildReplayStartsFresh|StudioRepositoryHeadAndBaselineLayoutWrite|OlderPassedRunCanEstablishMerged|OneBuildPassRemainsReadableAfterItsBranchMovesOrDisappears|StudioSnapshotChangesAcrossLifecycle|BuildAndTeamStartSurfaceBoundedPolicyRefusal)$'
controlplane_build='^Test(StudioBuild|StudioDrop|CheckProject|StartBuild|FinishBuild|AddBuild|BuildTarget|BuildWorker|BuildAdopted|BuildSetup|SelectedProgram|DroppedBuild|FirstUseBuild)|^TestChangedStudioExampleReachesBuildThroughReview$'
controlplane_review='^Test((Test)?Repair|CheckFailures|OwnWords|DesignUpdates|DecisionAnswer|StudioDependency|StudioSlice|RepositoryBrief)|^TestDesignChangeRequestRefreshUsesItsAssignment$'
selected_controlplane="$pages|$first_controlplane|$parallel_controlplane"
first_compiler='^Test(CheckJudgesTheWorkingCopy|EvaluationAndGenerationUseTheExplicitParent)$'
generated_services='^Test(GenerateC4HTTPClient|GeneratedC4Evaluator|IncidentsV2SeedEvaluatesEndToEnd)$'

# Use the same selectors in execution and the shard ownership check.
select_group() {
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
  controlplane-parallel)
    run=$parallel_controlplane
    packages=(./internal/controlplane)
    ;;
  controlplane-build)
    run=$controlplane_build
    skip=$selected_controlplane
    packages=(./internal/controlplane)
    ;;
  controlplane-review)
    run=$controlplane_review
    skip="$selected_controlplane|$controlplane_build"
    packages=(./internal/controlplane)
    ;;
  controlplane-remaining)
    skip="$selected_controlplane|$controlplane_build|$controlplane_review"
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
  designeval-services)
    run=$generated_services
    skip=$first_compiler
    packages=(./internal/designeval)
    ;;
  designeval)
    skip="$first_compiler|$generated_services"
    packages=(./internal/designeval)
    ;;
  cli)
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
    return 1
    ;;
  esac
}

# Check Go's actual test catalog for packages split across explicit shards.
# Other packages already have one owner in the plain or race package group.
check_shards() {
  local package group candidate listed test count i total
  local groups matches excludes
  for package in "$@"; do
    total=0
    groups=()
    matches=()
    excludes=()
    for group in pages controlplane-first controlplane-parallel controlplane-build \
      controlplane-review controlplane-remaining compiler-first testwriter-remaining \
      designeval-services designeval; do
      select_group "$group"
      for candidate in "${packages[@]}"; do
        if [ "$candidate" = "$package" ]; then
          groups+=("$group")
          matches+=("$run")
          excludes+=("$skip")
        fi
      done
    done
    if ! listed=$(bash .github/scripts/go-test.sh -vet=off -list . -- "$package"); then
      printf 'Failed to list tests for %s\n%s\n' "$package" "$listed" >&2
      return 1
    fi
    while IFS= read -r test; do
      if [[ ! $test =~ ^(Test|Example|Fuzz)[[:alnum:]_]*$ ]]; then
        continue
      fi
      count=0
      for ((i = 0; i < ${#groups[@]}; i++)); do
        if [[ $test =~ ${matches[i]} ]] &&
          { [ -z "${excludes[i]}" ] || [[ ! $test =~ ${excludes[i]} ]]; }; then
          count=$((count + 1))
        fi
      done
      if [ "$count" -ne 1 ]; then
        printf '%s %s has %d shard owners\n' "$package" "$test" "$count" >&2
        return 1
      fi
      total=$((total + 1))
    done <<< "$listed"
    if [ "$total" -eq 0 ]; then
      echo "No named tests found in $package" >&2
      return 1
    fi
    printf '%s: verified one shard owner for each of %d tests, examples and fuzz targets\n' "$package" "$total"
  done
}

# Match compiler input preparation to the package groups that use it.
if [ "$#" -eq 2 ] && [ "$1" = --prepare-fixtures ]; then
  case "$2" in
    pages) exit 0 ;;
    controlplane-*) profile=controlplane ;;
    other-concurrency) profile=project ;;
    compiler-first|testwriter-remaining|designeval-services|designeval|cli|other-plain)
      profile=declared
      ;;
    *) echo "Unknown root group: $2" >&2; exit 1 ;;
  esac
  GOWORK=off exec go run -mod=readonly ./.github/scripts/modprime root "$profile"
fi

if [ "$#" -eq 2 ] && [ "$1" = --check-shards ]; then
  select_group "$2"
  check_shards "${packages[@]}"
  exit
fi
if [ "$#" -ne 1 ]; then
  echo 'usage: test-root.sh group | --prepare-fixtures group | --check-shards [group]' >&2
  exit 1
fi
if [ "$1" = --check-shards ]; then
  check_shards ./internal/controlplane ./internal/testwriter ./internal/designeval
  exit
fi
select_group "$1"
exec bash .github/scripts/go-test.sh -vet=all -count=1 -timeout 20m -json \
  -run "$run" -skip "$skip" -- "${packages[@]}"
