// contract-sheet.tsx shows what the design says of the element or
// relationship the user selected on the system's diagram. For a service it
// is its contract: the state it owns, its areas, the methods it serves, its
// agents and their tools, the events and jobs it exchanges, and the clients
// it uses to reach other services. For a relationship it is what it carries
// and the client generated for it. For anything else (a person, an outside
// system) it is what the model says of it. Under a service or a
// relationship, the user can ask the Architect a question about it in their
// own words.

import React, { useEffect, useId, useMemo, useRef, useState } from "react";
import type { StudioClientPackageItem, StudioMethodSummaryItem, StudioServiceContractItem, StudioSnapshotResult } from "../types";
import { Badge, Button } from "../components/shadcn";
import { type ChangeKind, MARK_TONES, MARK_WORDS, diagramMarkOf, markOf, removedItems } from "./change-marks";
import { RemovedLine } from "./removed-line";
import { type StudioPlace, docOfSymbol } from "./doc-refs";
import { type StudioGesture, askAboutDiagram } from "./gestures";
import { type ModelElement, type ModelRelationship, carries, containerOf, indexModel } from "./system-model";
import { useUnsentDraft } from "./unsent";

// METHOD_KIND_LABELS names how a method is served.
const METHOD_KIND_LABELS: Readonly<Record<StudioMethodSummaryItem["kind"], string>> = {
  http: "HTTP",
  grpc: "gRPC",
  http_sse: "HTTP stream",
  grpc_stream: "gRPC stream",
  mcp_tool: "MCP tool",
  mcp_resource: "MCP resource",
};

// CLIENT_KIND_LABELS names how a generated client reaches its target.
const CLIENT_KIND_LABELS: Readonly<Record<StudioClientPackageItem["kind"], string>> = {
  grpc: "gRPC",
  http: "HTTP",
  mcp: "MCP",
  pulse_stream: "event stream",
  pulse_pool: "job pool",
  external: "outside system",
};

// ContractSheetProps gives the sheet the snapshot, the key of what the user
// selected, and what to do when the user closes it.
export interface ContractSheetProps {
  studio: StudioSnapshotResult;
  selectedKey: string;
  // takeKeyboard moves the keyboard to the sheet when it opens. The view
  // sets it when the user opened the sheet from the list of services; a
  // selection made on the diagram leaves the keyboard on the diagram, where
  // the arrow keys move on to the next element.
  takeKeyboard: boolean;
  onClose: () => void;
  // onGo receives the place the user asks for: the document that describes
  // a method of the service.
  onGo: (place: StudioPlace) => void;
  // onGesture sends the Architect the user's question about the service or
  // relationship. It may return a promise; a rejection's message is shown
  // with the question kept.
  onGesture?: (gesture: StudioGesture) => Promise<void> | void;
}

// ContractSheet renders the sheet for the selected element or relationship,
// or nothing when the key names neither.
export function ContractSheet({ studio, selectedKey, takeKeyboard, onClose, onGo, onGesture }: ContractSheetProps) {
  const index = useMemo(() => indexModel(studio.model_json), [studio.model_json]);
  const sheet = useRef<HTMLElement>(null);
  useEffect(() => {
    if (takeKeyboard) {
      sheet.current?.focus();
    }
  }, [takeKeyboard, selectedKey]);
  // An instance of a container in a deployment shows the container's
  // contract.
  const target = index.element(selectedKey)?.instanceOf ?? selectedKey;
  const contract = studio.service_contracts.find((item) => (item.container_key ?? item.service_key) === target);
  const relationship = contract === undefined ? index.relationship(selectedKey) : undefined;
  const element = contract === undefined && relationship === undefined ? index.element(selectedKey) : undefined;
  if (contract === undefined && relationship === undefined && element === undefined) {
    return null;
  }
  const title =
    contract?.title ??
    (relationship !== undefined ? relationship.source.name + " → " + relationship.destination.name : element?.name);
  // ask sends the user's question about the target, named in the words;
  // there is none while the page takes no question.
  const ask =
    onGesture === undefined
      ? () => undefined
      : (kind: "container" | "relationship", key: string, name: string) => (question: string) =>
          onGesture(askAboutDiagram(kind, key, name, question));
  return (
    <section
      className="studio-contract-sheet"
      aria-label="What the design says of the selection"
      data-selected-key={selectedKey}
      ref={sheet}
      tabIndex={-1}
      onKeyDown={(event) => {
        if (event.key === "Escape") {
          event.stopPropagation();
          onClose();
        }
      }}
    >
      <div className="studio-contract-head">
        <h3 className="studio-contract-title">{title}</h3>
        <Button className="studio-contract-close" variant="ghost" onClick={onClose}>
          Close
        </Button>
      </div>
      {contract !== undefined && <ServiceContract contract={contract} studio={studio} onGo={onGo} />}
      {relationship !== undefined && <Relationship relationship={relationship} studio={studio} />}
      {element !== undefined && <Element element={element} studio={studio} />}
      {contract !== undefined && (
        <AskAboutIt
          key={"container:" + target}
          name={"the service “" + contract.title + "” (" + target + ")"}
          onAsk={ask("container", target, "the service “" + contract.title + "” (" + target + ")")}
        />
      )}
      {relationship !== undefined && (
        <AskAboutIt
          key={"relationship:" + selectedKey}
          name={"the relationship " + title + " (" + selectedKey + ")"}
          onAsk={ask("relationship", selectedKey, "the relationship " + title + " (" + selectedKey + ")")}
        />
      )}
    </section>
  );
}

// AskAboutIt asks the Architect the user's own question about what the
// sheet shows, named by name. onAsk sends it and may return a promise: while
// it runs the form says so, a rejection keeps the question and says why, and
// once it is taken the field is cleared and the form says it was sent.
// Without onAsk (while what the Studio shows may be stale) the question is
// kept and cannot be sent.
function AskAboutIt({ name, onAsk }: { name: string; onAsk?: (question: string) => Promise<void> | void }) {
  const fieldId = useId();
  const [question, setQuestion] = useState("");
  const [sending, setSending] = useState(false);
  const [sent, setSent] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const asked = question.trim();
  useUnsentDraft("Question about " + name, question);
  const send = async () => {
    if (onAsk === undefined) {
      return;
    }
    setSending(true);
    setSent(false);
    setFailure(undefined);
    try {
      await onAsk(asked);
      setQuestion("");
      setSent(true);
    } catch (problem) {
      setFailure(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setSending(false);
    }
  };
  return (
    <form
      className="studio-contract-ask"
      onSubmit={(event) => {
        event.preventDefault();
        if (asked !== "" && !sending) {
          void send();
        }
      }}
    >
      <label className="studio-contract-text" htmlFor={fieldId}>
        Ask the Architect about {name}
      </label>
      <textarea
        id={fieldId}
        className="highbay-input studio-contract-question"
        rows={3}
        value={question}
        readOnly={sending}
        onChange={(event) => {
          setQuestion(event.target.value);
          setSent(false);
        }}
        onKeyDown={(event) => {
          // Cmd+Enter or Ctrl+Enter sends, as in the composer.
          if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
            event.preventDefault();
            event.currentTarget.form?.requestSubmit();
          }
        }}
      />
      {sending && (
        <p className="studio-change-detail studio-contract-sending" role="status">
          Sending to the Architect…
        </p>
      )}
      {sent && (
        <p className="studio-change-detail studio-contract-sent" role="status">
          Sent. The Architect answers in the conversation.
        </p>
      )}
      {failure !== undefined && (
        <p className="studio-change-error" role="alert">
          That did not go through: {failure}
        </p>
      )}
      <Button type="submit" className="studio-contract-ask-send" aria-disabled={asked === "" || sending || onAsk === undefined}>
        Send to the Architect
      </Button>
    </form>
  );
}

// ServiceContract renders the contract of one service, under its title.
function ServiceContract({
  contract,
  studio,
  onGo,
}: {
  contract: StudioServiceContractItem;
  studio: StudioSnapshotResult;
  onGo: (place: StudioPlace) => void;
}) {
  const areas = contract.area_keys.map((key) => studio.areas.find((area) => area.key === key)?.title ?? key);
  // markIn is what the change on screen does to an item of this service.
  const markIn = (kind: ChangeKind, key: string) => markOf(studio, kind, key, contract.service_key);
  return (
    <>
      <ChangeMark mark={markOf(studio, "service", contract.service_key)} what="service" />
      {contract.description !== undefined && <p className="studio-contract-text">{contract.description}</p>}
      {contract.doc_file === undefined ? (
        <Badge variant="outline">Specification pending</Badge>
      ) : (
        <Button
          className="studio-contract-spec"
          variant="ghost"
          onClick={() => contract.doc_file !== undefined && onGo({ view: "doc", path: contract.doc_file })}
        >
          Read the specification
        </Button>
      )}
      {contract.owned_state.length > 0 && <Fact name="Owns" values={contract.owned_state} />}
      {areas.length > 0 && <Fact name="Areas" values={areas} />}
      {contract.methods.length > 0 && (
        <Part title="Methods">
          {contract.methods.map((method) => (
            <MethodLine key={method.name} method={method} studio={studio} onGo={onGo} mark={markIn("method", method.name)} />
          ))}
        </Part>
      )}
      {contract.agents.length > 0 && (
        <Part title="Agents">
          {contract.agents.map((agent) => (
            <li key={agent.agent_id}>
              <span className="studio-contract-name">{agent.agent_id}</span>
              <ChangeMark mark={markIn("agent", agent.agent_id)} what="agent" />
              <span className="studio-contract-text">
                Up to {agent.max_tool_calls} tool calls and {agent.max_execution_seconds}s per run.
              </span>
            </li>
          ))}
        </Part>
      )}
      {contract.agent_tools.length > 0 && (
        <Part title="Agent tools">
          {contract.agent_tools.map((tool) => (
            <li key={tool.id}>
              <span className="studio-contract-name">{tool.name}</span>
              <ChangeMark mark={markIn("tool", tool.id)} what="tool" />
              {tool.bounded_result && <Badge variant="outline">Bounded result</Badge>}
              {tool.requires_confirmation && <Badge variant="outline">Waits for a person's approval</Badge>}
              <span className="studio-contract-text">{tool.description}</span>
              {tool.injected_fields.length > 0 && (
                <span className="studio-contract-text">Filled in by the system: {tool.injected_fields.join(", ")}</span>
              )}
            </li>
          ))}
        </Part>
      )}
      {(contract.publishes.length > 0 || contract.subscribes.length > 0) && (
        <Part title="Events">
          {contract.publishes.map((event) => (
            <li key={"p" + event.stream_key + event.topic}>
              Publishes <code>{event.topic}</code> on <code>{event.stream_key}</code>{" "}
              <ChangeMark mark={markOf(studio, "stream", event.stream_key)} what="event stream" />
            </li>
          ))}
          {contract.subscribes.map((event) => (
            <li key={"s" + event.stream_key + event.topic}>
              Consumes <code>{event.topic}</code> from <code>{event.stream_key}</code>{" "}
              <ChangeMark mark={markOf(studio, "stream", event.stream_key)} what="event stream" />
            </li>
          ))}
        </Part>
      )}
      {(contract.dispatches.length > 0 || contract.processes.length > 0) && (
        <Part title="Jobs">
          {contract.dispatches.map((job) => (
            <li key={"d" + job.pool_key + job.job_type}>
              Hands over <code>{job.job_type}</code> to <code>{job.pool_key}</code>{" "}
              <ChangeMark mark={markOf(studio, "pool", job.pool_key)} what="job pool" />
            </li>
          ))}
          {contract.processes.map((job) => (
            <li key={"r" + job.pool_key + job.job_type}>
              Runs <code>{job.job_type}</code> from <code>{job.pool_key}</code>{" "}
              <ChangeMark mark={markOf(studio, "pool", job.pool_key)} what="job pool" />
            </li>
          ))}
        </Part>
      )}
      {contract.clients.length > 0 && (
        <Part title="Clients it uses">
          {contract.clients.map((client) => (
            <ClientLine
              key={client.package_name + client.target_key}
              client={client}
              mark={markIn("client", client.package_name)}
            />
          ))}
        </Part>
      )}
      <RemovedLine
        items={[
          ...removedItems(studio, ["method", "agent", "tool", "client"], contract.service_key),
          ...removedItems(studio, ["component"], contract.container_key ?? contract.service_key),
        ]}
      />
    </>
  );
}

// Relationship renders what one relationship carries, and the clients the
// calling service uses for it when some are generated.
function Relationship({ relationship, studio }: { relationship: ModelRelationship; studio: StudioSnapshotResult }) {
  const caller = studio.service_contracts.find(
    (item) => (item.container_key ?? item.service_key) === containerOf(relationship.source)
  );
  const clients = (caller?.clients ?? []).filter((client) => carries(relationship, client));
  return (
    <>
      <ChangeMark mark={diagramMarkOf(studio, relationship.key)} what="relationship" />
      {relationship.description !== "" && <p className="studio-contract-text">{relationship.description}</p>}
      {relationship.technology !== undefined && <Fact name="Carried by" values={[relationship.technology]} />}
      {clients.length > 0 && (
        <Part title="Clients used for it">
          {clients.map((client) => (
            <ClientLine
              key={client.package_name}
              client={client}
              mark={caller === undefined ? undefined : markOf(studio, "client", client.package_name, caller.service_key)}
            />
          ))}
        </Part>
      )}
    </>
  );
}

// Element renders what the model says of an element that has no contract,
// and what the change on screen does to it.
function Element({ element, studio }: { element: ModelElement; studio: StudioSnapshotResult }) {
  const kinds: Readonly<Record<ModelElement["kind"], string>> = {
    person: "Person",
    system: element.external ? "Outside system" : "Software system",
    container: "Container",
    component: "Component",
    deployment: "Deployment node",
    infrastructure: "Infrastructure node",
    instance: "Container instance",
  };
  return (
    <>
      <ChangeMark mark={diagramMarkOf(studio, element.key)} what={kinds[element.kind].toLowerCase()} />
      <Fact name="Kind" values={[element.technology === undefined ? kinds[element.kind] : kinds[element.kind] + " · " + element.technology]} />
      {element.description !== undefined && <p className="studio-contract-text">{element.description}</p>}
    </>
  );
}

// MethodLine shows one method of a service: how it is served, what it takes
// and returns, the errors it declares, and a way to the design document
// that mentions it when one does.
function MethodLine({
  method,
  studio,
  onGo,
  mark,
}: {
  method: StudioMethodSummaryItem;
  studio: StudioSnapshotResult;
  onGo: (place: StudioPlace) => void;
  mark: StudioChangeMark;
}) {
  const doc = docOfSymbol(studio, method.doc_symbol);
  return (
    <li data-method={method.name}>
      <span className="studio-contract-name">{method.name}</span> <Badge variant="outline">{METHOD_KIND_LABELS[method.kind]}</Badge>
      <ChangeMark mark={mark} what="method" />
      {method.description !== undefined && <span className="studio-contract-text">{method.description}</span>}
      {(method.payload_summary !== undefined || method.result_summary !== undefined) && (
        <code className="studio-contract-shape">
          {method.payload_summary ?? "()"} → {method.result_summary ?? "()"}
        </code>
      )}
      {method.errors.length > 0 && <span className="studio-contract-text">Errors: {method.errors.join(", ")}</span>}
      {doc !== undefined && (
        <Button className="studio-contract-doc" variant="ghost" onClick={() => onGo({ view: "doc", path: doc })}>
          Read in the design doc
        </Button>
      )}
    </li>
  );
}

// ClientLine shows one generated client: its package, what it reaches and
// how, and the operations it wraps.
function ClientLine({ client, mark }: { client: StudioClientPackageItem; mark: StudioChangeMark }) {
  return (
    <li>
      <span className="studio-contract-name">{client.package_name}</span>
      <ChangeMark mark={mark} what="client" />
      <span className="studio-contract-text">
        Reaches {client.target_key} ({CLIENT_KIND_LABELS[client.kind]})
        {client.operations.length > 0 && ": " + client.operations.join(", ")}
      </span>
    </li>
  );
}

// StudioChangeMark is what the change on screen does to an item of the
// sheet, undefined when nothing.
type StudioChangeMark = ReturnType<typeof markOf>;

// ChangeMark shows what the change on screen does to an item of the sheet
// (what names its kind for the badge's title), or nothing.
function ChangeMark({ mark, what }: { mark: StudioChangeMark; what: string }) {
  return mark === undefined ? null : (
    <Badge variant={MARK_TONES[mark]} data-mark="change" title={"What this change does to the " + what + "."}>
      {MARK_WORDS[mark]}
    </Badge>
  );
}

// Part is one titled list of the sheet.
function Part({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div className="studio-contract-part">
      <h4 className="studio-contract-part-title">{title}</h4>
      <ul>{children}</ul>
    </div>
  );
}

// Fact is one named line of the sheet.
function Fact({ name, values }: { name: string; values: readonly string[] }) {
  return (
    <p className="studio-contract-fact">
      <span className="studio-contract-fact-name">{name}:</span> {values.join(", ")}
    </p>
  );
}
