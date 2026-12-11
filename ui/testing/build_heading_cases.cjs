// Share the model's expected Build headings with the real-browser layout check.
const preparing = { state: "preparing" };

module.exports = [
  { title: "Generating service contracts and code", phase: "preparing", setup: { ...preparing, step: "prepare_base" } },
  { title: "Carrying checked services forward", phase: "preparing", setup: { ...preparing, step: "carry_work" } },
  { title: "Preparing working copies", phase: "preparing", setup: { ...preparing, step: "prepare_workers" } },
  { title: "Starting build agents", phase: "preparing", setup: { ...preparing, step: "start_workers" } },
  { title: "Build setup stopped", phase: "setup_blocked", setup: { state: "stopped" } },
  { title: "Verification passed", phase: "review_ready" },
  { title: "Verification failed", phase: "verification_failed", attempt: "failed" },
  { title: "Verification did not finish", phase: "verification_failed", attempt: "not_completed" },
  { title: "Verification could not start", phase: "verification_blocked" },
  { title: "Running tests against the assembled build", phase: "verifying" },
  { title: "Repairing", phase: "repairing" },
  { title: "Build paused", phase: "implementing", paused: true },
  { title: "Build in progress", phase: "implementing" },
  { title: "Building the service", phase: "implementing", total: 1, checked: 0 },
  { title: "Service checked", phase: "implementing", total: 1, checked: 1 },
  { title: "99 of 99 services checked", phase: "implementing", total: 99, checked: 99 },
];
