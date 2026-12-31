// Match diagram elements and generated client destinations to evaluated Goa contracts.
import type { StudioClientPackage, StudioServiceContract } from "../types";

// serviceContractForElement resolves only the Model key recorded on a bound contract.
export function serviceContractForElement(contracts: readonly StudioServiceContract[], modelKey: string | undefined) {
  return modelKey === undefined ? undefined : contracts.find((contract) => contract.container_key === modelKey);
}

// modelClientTarget returns the Model destination of a generated RPC or external client.
export function modelClientTarget(client: StudioClientPackage) {
  return client.kind === "pulse_stream" || client.kind === "pulse_pool" ? undefined : client.target_key;
}

// serviceContractForClient resolves a generated client's destination when it owns a service contract.
export function serviceContractForClient(contracts: readonly StudioServiceContract[], client: StudioClientPackage) {
  return serviceContractForElement(contracts, modelClientTarget(client));
}
