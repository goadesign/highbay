// What a Start or Retry lets Highbay run on the person's machine before
// design or planning, in the words the controls that offer it show.
import type { WorkspaceAdoption } from "../types";
import { heldDesign, restartableCheck } from "./adoption";

export interface DesignStartNoticeOptions {
  migration?: boolean;
  // standalone describes a migration started on its own from Discover, with
  // no request saved beside it. It implies migration.
  standalone?: boolean;
  // commit names the checked commit when nothing beside the notice does.
  commit?: string;
  // carded describes checks started from an existing proposal or agreed design,
  // avoiding promises about starting a new design draft. Its card names the
  // commit, so the notice does not.
  carded?: boolean;
}

// dependencyNotice says what a Start or Retry runs when the dependency check
// comes first: Go selects the commit's modules, which can download them, then
// Highbay runs each check the commit still needs. Untested commits run the
// tests and, when the tests find services the design must name, the design.
// designAfter says whether the design can still run once the tests passed.
function dependencyNotice(adoption: WorkspaceAdoption, designAfter: boolean): string {
  const tested = adoption.baseline?.state === "passed" && adoption.baseline.commit === adoption.repository.commit;
  return !tested ? "Checking dependencies may download Go modules. Highbay then runs your tests and, if needed, your Goa design locally."
    : designAfter ? "Checking dependencies may download Go modules. Highbay then runs your Goa design locally if needed."
      : "Checking dependencies may download Go modules. No project code runs.";
}

// Start and retry actions say what the click lets Highbay run on the person's
// machine, before design: the tests, and on a Goa commit the dependency check,
// which can download Go modules, and the design when its services must be
// found. Plain Go commits have no design checks. A Start with nothing left to
// run says nothing.
export function designStartNotice(
  adoption: WorkspaceAdoption | undefined,
  options?: DesignStartNoticeOptions,
): string | undefined {
  const standalone = options?.standalone === true;
  const migration = options?.migration === true || standalone;
  const carded = options?.carded === true;
  const commit = carded ? undefined : options?.commit;
  const goa = adoption !== undefined && adoption.repository.class !== "go";
  switch (adoption?.next_action) {
    case "run_baseline": {
      // The tests decide whether the design must run to find its services.
      if (carded) {
        return goa ? "Highbay may download Go modules, then runs your project tests and, if needed, your Goa design locally."
          : "Highbay runs your project tests locally.";
      }
      const failed = standalone ? "the migration stays saved and planning waits." : "your request stays saved and design waits.";
      return goa ? `Highbay may download Go modules, then runs your tests and, if needed, your Goa design locally. If tests fail, ${failed}`
        : `Highbay runs your tests locally to catch existing failures before ${standalone ? "planning" : "design"}. If they fail, ${failed}`;
    }
    case "wait_for_baseline":
      if (adoption.baseline?.state === "stopping") return undefined;
      if (carded) {
        return goa
          ? "Tests are running. Choose ‘Check current commit’ to use this commit once they pass. Highbay may then download Go modules and run your Goa design locally if needed."
          : "Tests are running. Choose ‘Check current commit’ to use this commit once they pass.";
      }
      return goa ? "Once the running tests pass, Highbay may download Go modules and run your Goa design locally if needed."
        : "Design waits until the running tests pass.";
    case "prepare_service_imports":
    case "retry_service_imports": {
      const design = commit === undefined ? "your Goa design" : `the Goa design on commit ${commit}`;
      return `Checking service boundaries may download Go modules. Highbay then runs ${design} locally${migration ? " before migration" : ""}.`;
    }
    case "checking_service_imports":
      return "Highbay is comparing service imports with the committed Goa design.";
    case "check_design_dependencies":
      // The services are known once the tests passed here: a commit whose
      // design must run to find them offers prepare_service_imports instead.
      return dependencyNotice(adoption, false);
    case "retry_design_dependencies":
      // After the retry, the design runs when the tests found services it
      // must name.
      return dependencyNotice(adoption, true);
    case "review_service_imports":
      // The review's findings come from the committed service inventory, so
      // its Starts run no design. A passed check leaves nothing to run.
      return adoption.dependency_check?.state === "passed" ? undefined
        : dependencyNotice(adoption, false);
    case "checking_design_dependencies":
      // The running check's card says why it runs, and a passed check keeps
      // the slot with nothing running. Only a stop holds design meanwhile.
      return adoption.dependency_check?.state === "stopping" ? heldDesign("dependencies") : undefined;
    case "restart_check":
      return heldDesign(restartableCheck(adoption)?.check === "dependencies" ? "dependencies" : "baseline");
  }
}
