// Technical details keep a program's own output for a failure the person did
// not cause out of the way until the person asks for it.
import { useId, useState } from "react";
import { Button } from "./primitives";
import { Icon } from "./icon";

// TechnicalDetails shows output, in monospace, behind a closed toggle. Views
// place it after their recovery actions, so the first thing a person meets is
// what they can do.
export function TechnicalDetails({ output }: { output: string }) {
  const id = useId();
  const [open, setOpen] = useState(false);
  return (
    <div className="technical-details">
      <Button variant="ghost" aria-controls={id} aria-expanded={open} onClick={() => setOpen(!open)}>
        <Icon name="chevron" />
        Technical details
      </Button>
      <pre id={id} className="adoption-output-pre" tabIndex={0} hidden={!open}>{output}</pre>
    </div>
  );
}
