// try-live.tsx renders the Try Live drawer of the Studio: where the live
// target stands (the candidate build started so the user can try its
// services), its services and the prompt versions it serves, a way to stop
// it, the model its agents call with a way to change it, and requests to
// the Builder, who alone starts the live target and tries prompt drafts.
// The drawer hands each request to the page; it changes nothing itself.

import React, { useEffect, useId, useRef, useState } from "react";
import type { ConfigureModelPayload, LiveTargetStatus, ModelConnection } from "../types";
import { Button } from "../components/shadcn";
import { liveWords, modelWords } from "./live-model";
import { useUnsentDraft } from "./unsent";

// Provider is a model provider the agents can call directly.
type Provider = NonNullable<ConfigureModelPayload["provider"]>;

// TryLiveProps gives the drawer the live target, the model, and the page's
// handlers. A handler may return a promise: the drawer says the request is
// being sent until it settles, and says the reason when it is rejected.
export interface TryLiveProps {
  // live is the live target, null until the page has it.
  live: LiveTargetStatus | null;
  // model is the model the agents call, null until the page has it.
  model: ModelConnection | null;
  onClose: () => void;
  onStopLiveTarget?: () => Promise<void> | void;
  onConfigureModel?: (payload: ConfigureModelPayload) => Promise<void> | void;
  // onAskBuilder sends the Builder a request in the user's words, about
  // one service when the request names one.
  onAskBuilder?: (text: string, serviceKey?: string) => Promise<void> | void;
}

// TryLive renders the drawer.
export function TryLive({ live, model, onClose, onStopLiveTarget, onConfigureModel, onAskBuilder }: TryLiveProps) {
  const titleId = useId();
  const drawer = useRef<HTMLElement>(null);
  const [sending, setSending] = useState<string | undefined>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [sent, setSent] = useState<string | undefined>(undefined);
  // The model form: a provider and model name, or a gateway address. It
  // starts from the model in use and follows it, when the page has it only
  // later, until the user edits it.
  const connection = model?.connection;
  const [mode, setMode] = useState<"direct" | "gateway">(connection?.kind === "gateway" ? "gateway" : "direct");
  const [provider, setProvider] = useState<Provider>(connection?.kind === "direct" ? connection.provider : "anthropic");
  const [modelName, setModelName] = useState(connection?.kind === "direct" ? connection.model_name : "");
  const [gateway, setGateway] = useState(connection?.kind === "gateway" ? connection.gateway_addr : "");
  const [edited, setEdited] = useState(false);
  useEffect(() => {
    if (edited || model === null) {
      return;
    }
    const { connection } = model;
    setMode(connection.kind === "gateway" ? "gateway" : "direct");
    if (connection.kind === "direct") {
      setProvider(connection.provider);
      setModelName(connection.model_name);
    }
    if (connection.kind === "gateway") {
      setGateway(connection.gateway_addr);
    }
  }, [model, edited]);
  // The request for a prompt draft, and the service it is about.
  const [draft, setDraft] = useState("");
  // A prompt draft written and not sent counts as unsent words.
  useUnsentDraft("Prompt draft for the Builder", draft);
  const [draftService, setDraftService] = useState("");
  useEffect(() => {
    drawer.current?.focus();
  }, []);

  // choose switches the model form between a provider and a gateway.
  const choose = (next: "direct" | "gateway") => {
    setEdited(true);
    setMode(next);
  };

  // send runs one request, records how it went, and reports whether the
  // request went through.
  const send = async (name: string, request: () => Promise<void> | void, done?: string): Promise<boolean> => {
    setSending(name);
    setFailure(undefined);
    setSent(undefined);
    try {
      await request();
      setSent(done);
      return true;
    } catch (problem) {
      setFailure(problem instanceof Error ? problem.message : String(problem));
      return false;
    } finally {
      setSending(undefined);
    }
  };

  const target = live?.live_target;
  const running = target?.state === "running" ? target : undefined;
  const services = running?.services ?? [];
  const canStart = target === undefined || target.state === "none" || target.state === "ended";
  return (
    <section
      className="studio-drawer studio-live-drawer"
      aria-labelledby={titleId}
      ref={drawer}
      tabIndex={-1}
      onKeyDown={(event) => {
        if (event.key === "Escape") {
          event.stopPropagation();
          onClose();
        }
      }}
    >
      <div className="studio-drawer-head">
        <h2 id={titleId} className="studio-drawer-title">
          Try it live
        </h2>
        <Button variant="ghost" className="studio-drawer-close" onClick={onClose}>
          Close
        </Button>
      </div>
      {sending !== undefined && (
        <p className="studio-drawer-status" role="status">
          {sending}…
        </p>
      )}
      {sent !== undefined && (
        <p className="studio-drawer-status" role="status">
          {sent}
        </p>
      )}
      {failure !== undefined && (
        <p className="studio-drawer-failure" role="alert">
          That did not go through: {failure}
        </p>
      )}

      <div className="studio-live-part">
        <h3 className="studio-change-group-title">Live target</h3>
        <p className="studio-live-state">{live === null ? "The live target is not known yet." : liveWords(live)}</p>
        {services.length > 0 && (
          <ul className="studio-changes">
            {services.map((service) => (
              <li key={service.service_key} className="studio-change" data-service-key={service.service_key}>
                <span className="studio-change-summary">
                  <strong>{service.service_key}</strong> at <code>{service.url}</code>
                </span>
                {service.available_prompts.length > 0 && (
                  <span className="studio-change-detail">Prompts: {service.available_prompts.join(", ")}</span>
                )}
              </li>
            ))}
          </ul>
        )}
        {running !== undefined && running.prompts.length > 0 && (
          <p className="studio-change-detail">
            Prompt versions in use:{" "}
            {running.prompts
              .map((prompt) => (prompt.service_key === undefined ? "" : prompt.service_key + " · ") + prompt.prompt_id + " " + prompt.version)
              .join(", ")}
          </p>
        )}
        <div className="studio-change-actions">
          {running !== undefined && onStopLiveTarget !== undefined && (
            <Button
              className="studio-live-stop"
              disabled={sending !== undefined}
              onClick={() => void send("Stopping the live target", onStopLiveTarget)}
            >
              Stop the live target
            </Button>
          )}
          {canStart && onAskBuilder !== undefined && (
            <Button
              className="studio-live-ask-start"
              disabled={sending !== undefined}
              onClick={() =>
                void send(
                  "Asking the Builder",
                  () => onAskBuilder("Please start the live target for this build so I can try it."),
                  "The Builder was asked to start the live target."
                )
              }
            >
              Ask the Builder to start it
            </Button>
          )}
        </div>
      </div>

      {/* Without a handler (while what the Studio shows may be stale), or
          once the live target stopped, the draft stays and cannot be sent. */}
      {(running !== undefined || draft.trim() !== "") && (
        <form
          className="studio-live-part studio-live-draft"
          onSubmit={(event) => {
            event.preventDefault();
            const words = draft.trim();
            if (words !== "" && running !== undefined && onAskBuilder !== undefined) {
              void send(
                "Asking the Builder",
                () =>
                  onAskBuilder(
                    "Please try this prompt draft on the live target: " + words,
                    draftService === "" ? undefined : draftService
                  ),
                "The Builder was asked to try the prompt draft."
              ).then((sentDraft) => {
                // The draft stays when the request did not go through.
                if (sentDraft) {
                  setDraft("");
                }
              });
            }
          }}
        >
          <h3 className="studio-change-group-title">Try a prompt draft</h3>
          {services.length > 1 && (
            <label className="studio-live-field">
              Service
              <select className="highbay-input" value={draftService} onChange={(event) => setDraftService(event.target.value)}>
                <option value="">Any service</option>
                {services.map((service) => (
                  <option key={service.service_key} value={service.service_key}>
                    {service.service_key}
                  </option>
                ))}
              </select>
            </label>
          )}
          <label className="studio-live-field">
            What should the Builder try?
            <textarea
              className="highbay-input studio-live-draft-words"
              rows={3}
              value={draft}
              onChange={(event) => setDraft(event.target.value)}
            />
          </label>
          <Button
            className="studio-live-draft-send"
            type="submit"
            disabled={draft.trim() === "" || sending !== undefined || running === undefined || onAskBuilder === undefined}
          >
            Ask the Builder to try it
          </Button>
        </form>
      )}

      <div className="studio-live-part">
        <h3 className="studio-change-group-title">Model</h3>
        <p className="studio-live-model">{modelWords(model)}</p>
        {/* Without a handler the settings stay and cannot be saved. */}
        <form
          className="studio-live-model-form"
          onSubmit={(event) => {
            event.preventDefault();
            const payload: ConfigureModelPayload | undefined =
              mode === "direct"
                ? modelName.trim() === ""
                  ? undefined
                  : { provider, model_name: modelName.trim() }
                : gateway.trim() === ""
                  ? undefined
                  : { gateway_addr: gateway.trim() };
            if (payload !== undefined && onConfigureModel !== undefined) {
              void send("Changing the model", () => onConfigureModel(payload), "The model was changed.");
            }
          }}
        >
          <div className="studio-change-actions" role="group" aria-label="How the agents reach the model">
            <Button variant="pill" aria-pressed={mode === "direct"} onClick={() => choose("direct")}>
              A provider
            </Button>
            <Button variant="pill" aria-pressed={mode === "gateway"} onClick={() => choose("gateway")}>
              A model gateway
            </Button>
          </div>
          {mode === "direct" ? (
            <>
              <label className="studio-live-field">
                Provider
                <select
                  className="highbay-input"
                  value={provider}
                  onChange={(event) => {
                    setEdited(true);
                    setProvider(event.target.value === "openai" ? "openai" : "anthropic");
                  }}
                >
                  <option value="anthropic">Anthropic</option>
                  <option value="openai">OpenAI</option>
                </select>
              </label>
              <label className="studio-live-field">
                Model name
                <input
                  className="highbay-input studio-live-model-name"
                  value={modelName}
                  onChange={(event) => {
                    setEdited(true);
                    setModelName(event.target.value);
                  }}
                />
              </label>
            </>
          ) : (
            <label className="studio-live-field">
              Gateway address (host:port)
              <input
                className="highbay-input studio-live-gateway"
                value={gateway}
                onChange={(event) => {
                  setEdited(true);
                  setGateway(event.target.value);
                }}
              />
            </label>
          )}
          <Button
            className="studio-live-model-save"
            type="submit"
            disabled={
              (mode === "direct" ? modelName.trim() === "" : gateway.trim() === "") ||
              sending !== undefined ||
              onConfigureModel === undefined
            }
          >
            Use this model
          </Button>
        </form>
      </div>
    </section>
  );
}
