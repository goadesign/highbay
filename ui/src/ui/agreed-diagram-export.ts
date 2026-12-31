// The request that downloads a diagram of an agreed design, shared by every
// diagram on the page.
import { createContext } from "react";
import type { Outcome } from "../transport";
import type { Operations } from "../types";

type ExportView = Operations["export_agreed_design_view"];

// AgreedDiagramExport renders the chosen view from the recorded agreement.
export type AgreedDiagramExport = (input: ExportView["request"]) => Promise<Outcome<ExportView["result"]>>;

// AgreedDiagramExportContext carries the page's export request to every
// diagram of an agreed design, including those inside documents and flows.
export const AgreedDiagramExportContext = createContext<AgreedDiagramExport | undefined>(undefined);
