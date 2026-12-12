// A selected agent detail reads the latest printable line for its own assignment.
import React, { useEffect, useState } from "react";
import type { Transport } from "../transport";
import type { GetAgentTerminalOutputRequest } from "../types";

// TerminalOutputLine reads one line at a time while the detail is visible.
export function TerminalOutputLine({ request, call }: {
  request: GetAgentTerminalOutputRequest;
  call: Transport;
}) {
  const key = JSON.stringify(request);
  const [latest, setLatest] = useState<{ key: string; line?: string; notice?: string }>();
  const noTerminal = "No terminal is available for this agent.";

  useEffect(() => {
    let pending: AbortController | undefined;
    let nextRead: number | undefined;
    let failures = 0;
    function cancel() {
      pending?.abort();
      window.clearTimeout(nextRead);
    }
    async function refresh() {
      if (document.hidden) return;
      const read = new AbortController();
      pending = read;
      const result = await call("get_agent_terminal_output", request, read.signal);
      if (read.signal.aborted) return;
      if (result.ok) {
        failures = 0;
        const { reading } = result.result;
        if (reading.type === "output") {
          setLatest({ key, line: reading.value.line });
        } else {
          const notice = reading.value === "several_terminals"
            ? request.assignment.type === "architect"
              ? "More than one Architect terminal is running, so no single line shows here."
              : "More than one terminal is running for this agent, so no single line shows here."
            : reading.value === "no_terminal" ? noTerminal : undefined;
          setLatest({ key, notice });
        }
      } else if (++failures === 3) {
        setLatest({ key, notice: "Couldn’t read the terminal." });
      }
      nextRead = window.setTimeout(() => void refresh(), 1500);
    }
    function followVisible() {
      cancel();
      void refresh();
    }
    document.addEventListener("visibilitychange", followVisible);
    followVisible();
    return () => {
      cancel();
      document.removeEventListener("visibilitychange", followVisible);
    };
    // The key includes the complete typed request so rerenders keep this read
    // alive and changing the assignment cancels it.
  }, [call, key]);

  const current = latest?.key === key ? latest : undefined;
  const notice = current?.notice;
  if (notice !== undefined) return <p className="terminal-output-status" role="status">{notice}</p>;
  const line = current?.line;
  return line === undefined ? null : (
    <figure className="terminal-output">
      <figcaption>Latest terminal output</figcaption>
      <p className="terminal-output-line" title={line}>{line}</p>
    </figure>
  );
}
