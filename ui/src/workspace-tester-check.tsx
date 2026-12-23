// WorkspaceTesterCheck binds the existing check confirmation to a held Tester copy.
import React from "react";
import { UnconfirmedCheckNotice } from "./features/project/unconfirmed-check";
import type { TesterCheckRecovery } from "./types";
import type { AdoptionController } from "./workspace-adoption-controller";

export function WorkspaceTesterCheck({ check, adoption, disabled }: {
  check: TesterCheckRecovery;
  adoption: AdoptionController;
  disabled: boolean;
}) {
  const confirmation = adoption.confirmationFor(check.op_id);
  return (
    <UnconfirmedCheckNotice
      check={check}
      disabled={disabled}
      confirming={confirmation?.pending === "confirm"}
      error={confirmation?.error ?? null}
      guideOpen={adoption.isCheckGuideOpen(check.op_id)}
      onOpenGuide={() => adoption.openCheckGuide(check.op_id)}
      onCloseGuide={adoption.closeEvidence}
      onConfirm={(opID) => void adoption.confirmCheckStopped(opID)}
    />
  );
}
