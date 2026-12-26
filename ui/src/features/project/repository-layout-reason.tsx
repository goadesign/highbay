// Why an existing module needs a Goa design or a layout move, in the
// repository inspection's own counts and folders. Discover's start choice and
// a migration that is ready to plan both state it.
import type { RepositoryInspection } from "../../types";

// hasRepositoryLayoutReason reports whether the inspection recorded why this
// module needs a Goa design or a layout move: designs outside the service
// layout, no Goa design at all, or a missing project or service design.
export function hasRepositoryLayoutReason(repository: RepositoryInspection): boolean {
  return repository.outside_service_design_packages !== undefined || repository.class === "go" ||
    repository.findings.some(({ code }) => code === "missing_goa_project_design" || code === "missing_goa_service_design");
}

// RepositoryLayoutReason states the reason hasRepositoryLayoutReason found,
// in the inspection's own counts and folders. The start choice and a
// migration that is ready to plan put the same sentence in their own
// paragraph, only when hasRepositoryLayoutReason holds.
export function RepositoryLayoutReason({ repository }: { repository: RepositoryInspection }) {
  const outside = repository.outside_service_design_packages;
  const missingProjectDesign = repository.findings.some(({ code }) => code === "missing_goa_project_design");
  const missingServiceDesign = repository.findings.some(({ code }) => code === "missing_goa_service_design");
  if (outside !== undefined) {
    return (
      <>
        {outside.count === 1
          ? "Your Goa service design is in "
          : `Highbay found Goa service designs in ${outside.count} folders outside the service layout, including `}
        {outside.example_dir === "." ? "the module root" : <code>{outside.example_dir}/</code>}.
        {" "}Highbay looks for each service design in <code>services/&lt;service&gt;/design/</code>.
      </>
    );
  }
  if (repository.class === "go") {
    return <>This module has no Goa v3 design. Highbay needs a design to generate API code.</>;
  }
  return (
    <>
      This module is missing {missingProjectDesign ? <>a project design in <code>design/</code></> : null}
      {missingProjectDesign && missingServiceDesign ? " and " : null}
      {missingServiceDesign ? <>a service design in <code>services/&lt;service&gt;/design/</code></> : null}.
      {" "}Highbay uses Goa designs to generate API code.
    </>
  );
}
