// The trial shows services only after Highbay observes the selected candidate running.
import React, { useState } from "react";
import type { LiveTargetStatus, LiveTargetTrialRef, ModelConnection, Operations } from "../../types";
import { Button, LinkButton, ModalDialog, PillSwitch, Select, Textarea, TextInput } from "../../ui";
import { formatVerificationEnvironment } from "./verification-model";

const PROVIDER_LABELS: Readonly<Record<string, string>> = {
  anthropic: "Anthropic",
  openai: "OpenAI",
};

function formatProviderName(provider: string): string {
  return PROVIDER_LABELS[provider] ?? provider;
}

type TrialProvider = NonNullable<Operations["configure_model"]["request"]["provider"]>;
type ModelDraft = { kind: "direct"; provider: TrialProvider; model: string } |
  { kind: "gateway"; address: string };

interface LiveTrialDialogProps {
  selection: LiveTargetTrialRef;
  live?: LiveTargetStatus;
  nextModel?: ModelConnection;
  builderServices?: readonly string[];
  fromBuild: boolean;
  checking: boolean;
  verified?: boolean;
  pending: boolean;
  error?: string;
  notice?: string;
  onClose: () => void;
  onOpenChannel?: () => void;
  onAsk: (text: string, service?: string) => Promise<boolean>;
  onStop: (candidateCommit: string) => void;
  onConfigure: (model: Operations["configure_model"]["request"]) => void;
}

// LiveTrialDialog matches the observed candidate before showing its endpoints or Stop.
export function LiveTrialDialog({
  selection, live, nextModel, builderServices = [], fromBuild, checking, verified = !fromBuild && !checking,
  pending, error, notice, onClose, onOpenChannel, onAsk, onStop, onConfigure,
}: LiveTrialDialogProps) {
  const [serviceKey, setServiceKey] = useState(selection.service_key ?? "");
  const [words, setWords] = useState("");
  const observed = live?.live_target;
  const running = observed?.state === "running" && observed.candidate_commit === selection.candidate_commit ? observed : undefined;
  const services = running?.services ?? [];
  const availableServiceKeys = services.length > 0
    ? services.map((item) => item.service_key)
    : [...builderServices];
  const requestedSubject = availableServiceKeys.includes(serviceKey)
    ? serviceKey
    : availableServiceKeys.length > 1 && builderServices.length > 1
      ? availableServiceKeys[0]
      : undefined;
  const missingAssignedBuilder = builderServices.length > 1 &&
    (requestedSubject === undefined || !builderServices.includes(requestedSubject));
  const canAskBuilder = !missingAssignedBuilder;
  const preparing = observed?.state === "starting" && observed.candidate_commit === selection.candidate_commit;
  const askingStart = observed !== undefined && running === undefined && observed.state !== "not_confirmed_stopped" && !preparing;

  return <ModalDialog id="live-trial" variant="sheet" open title={fromBuild ? "Try running services" : "Try it first"} onClose={onClose}>
    <div className="trial-content">
      {error === undefined ? null : <p className="workspace-error" role="alert">{error}</p>}
      {notice === undefined ? null : <p role="status">{notice}</p>}
      {onOpenChannel === undefined || notice === undefined ? null : (
        <LinkButton variant="text" onClick={onOpenChannel}>Open Project channel</LinkButton>
      )}
      {observed === undefined && error === undefined ? <p role="status">Checking what is running…</p> : null}
      {observed?.state === "not_confirmed_stopped" ? <p role="alert">{observed.message}</p> : null}
      {preparing ? <p role="status">This result is starting.</p> : null}
      {running === undefined ? null : <>
        {checking
          ? <p>The assembled build is running locally{running.environment === undefined ? "" : ` (${formatVerificationEnvironment(running.environment)})`} while verification continues.</p>
          : verified
            ? <p>The verified result is running locally{running.environment === undefined ? "" : ` (${formatVerificationEnvironment(running.environment)})`}.</p>
            : <p>The assembled build is running locally{running.environment === undefined ? "" : ` (${formatVerificationEnvironment(running.environment)})`}.</p>}
        {services.length === 0 ? <p><code>{running.url}</code></p> : <dl className="trial-services">
          {services.map((item) => <React.Fragment key={item.service_key}>
            <dt>{item.service_key}</dt>
            <dd>
              <code>{item.url}</code>
              {item.available_prompts.length === 0 ? null : <small>Prompts: {item.available_prompts.join(", ")}</small>}
            </dd>
          </React.Fragment>)}
        </dl>}
        {running.prompts.length === 0 ? null : <section className="trial-overrides">
          <h2>Prompt overrides in use</h2>
          <ul>{running.prompts.map((prompt) => <li key={JSON.stringify([prompt.service_key, prompt.prompt_id])}>
            {prompt.service_key === undefined ? null : <>{prompt.service_key} · </>}
            <code>{prompt.prompt_id}</code> · {prompt.version}
          </li>)}</ul>
        </section>}
        <form className="trial-form" onSubmit={(event) => {
          event.preventDefault();
          if (pending || !canAskBuilder || words.trim() === "") return;
          const sent = words;
          void onAsk(sent, requestedSubject).then((ok) => { if (ok) setWords((current) => current === sent ? "" : current); });
        }}>
          {availableServiceKeys.length < 2 ? null : <label>
            Service
            <Select
              aria-label="Service"
              value={requestedSubject ?? ""}
              options={[
                ...(builderServices.length > 1 ? [] : [{ value: "", label: "Any service" }]),
                ...availableServiceKeys.map((key) => ({ value: key, label: key })),
              ]}
              onValueChange={setServiceKey}
            />
          </label>}
          {missingAssignedBuilder ? (
            <p role="status">
              No Builder is assigned to <code>{requestedSubject}</code> in this build.{" "}
              {onOpenChannel === undefined ? "Use Project channel to coordinate with the team." : (
                <LinkButton variant="text" onClick={onOpenChannel}>Ask in Project channel</LinkButton>
              )}
            </p>
          ) : null}
          <label>
            Ask a Builder to try something and report back
            <Textarea
              value={words}
              rows={3}
              disabled={!canAskBuilder}
              onChange={(event) => setWords(event.target.value)}
              onKeyDown={(event) => {
                if (event.nativeEvent.isComposing) return;
                if ((event.metaKey || event.ctrlKey) && event.key === "Enter" && !pending && canAskBuilder && words.trim() !== "") {
                  event.preventDefault();
                  const sent = words;
                  void onAsk(sent, requestedSubject).then((ok) => { if (ok) setWords((current) => current === sent ? "" : current); });
                }
              }}
            />
          </label>
          <Button type="submit" variant="primary" disabled={pending || !canAskBuilder || words.trim() === ""}>
            {pending ? "Sending…" : "Ask Builder"}
          </Button>
        </form>
        <Button variant="ghost" disabled={pending} onClick={() => onStop(running.candidate_commit)}>
          {pending ? "Stopping…" : "Stop running result"}
        </Button>
      </>}
      {askingStart ? <>
        {observed.state === "running" ? <p>A different result is running.</p>
          : observed.state === "ended" ? <p>{observed.message}</p>
          : observed.state === "starting" ? <p>Another result is starting.</p>
          : <p>The result isn’t running.</p>}
        {availableServiceKeys.length > 1 ? (
          <label className="trial-service-choice">
            Builder service
            <Select
              aria-label="Builder service"
              value={requestedSubject ?? availableServiceKeys[0]}
              options={availableServiceKeys.map((key) => ({ value: key, label: key }))}
              onValueChange={setServiceKey}
            />
          </label>
        ) : null}
        <Button variant="primary" disabled={pending || !canAskBuilder} onClick={() => void onAsk("Start this result so I can try it.", requestedSubject)}>
          {pending ? "Sending…" : "Ask a Builder to start it"}
        </Button>
      </> : null}
      {nextModel === undefined ? null : <TrialModel model={nextModel} active={running?.active_model}
        pending={pending} onConfigure={onConfigure} />}
    </div>
  </ModalDialog>;
}

// TrialModel edits the model for the next launch and shows the active choice separately.
function TrialModel({ model, active, pending, onConfigure }: {
  model: ModelConnection;
  active?: ModelConnection;
  pending: boolean;
  onConfigure: (model: Operations["configure_model"]["request"]) => void;
}) {
  const saved = model.connection;
  const [draft, setDraft] = useState<ModelDraft | null>(null);
  const choice = draft ?? (saved.kind === "gateway" ? { kind: "gateway", address: saved.gateway_addr }
    : { kind: "direct", provider: saved.kind === "direct" ? saved.provider : "anthropic", model: saved.kind === "direct" ? saved.model_name : "" });
  const current = active?.connection;
  const savedLabel = saved.kind === "none" ? "No model configured"
    : saved.kind === "gateway" ? saved.gateway_addr : `${formatProviderName(saved.provider)} · ${saved.model_name}`;
  const currentLabel = current === undefined ? undefined : current.kind === "none" ? "No model configured"
    : current.kind === "gateway" ? current.gateway_addr : `${formatProviderName(current.provider)} · ${current.model_name}`;
  const valid = choice.kind === "gateway" ? choice.address.trim() !== "" : choice.model.trim() !== "";
  return <section className="trial-model">
    <h2>Model for agents in your app</h2>
    {current === undefined ? null : current.kind === "none" ? <p>Not configured — agents inside the running app cannot answer until a model is set.</p>
      : <p>In use · {currentLabel}</p>}
    {currentLabel === savedLabel ? null : <p>Next start · {savedLabel}</p>}
    <form className="trial-form" onSubmit={(event) => {
      event.preventDefault();
      if (!valid || pending) return;
      onConfigure(choice.kind === "gateway" ? { gateway_addr: choice.address.trim() }
        : { provider: choice.provider, model_name: choice.model.trim() });
    }}>
      <div className="trial-connection-group">
        <span>Connection</span>
        <PillSwitch
          label="Connection"
          options={[
            {
              key: "direct",
              label: "Provider",
              selected: choice.kind === "direct",
              onSelect: () => setDraft({
                kind: "direct",
                provider: saved.kind === "direct" ? saved.provider : "anthropic",
                model: saved.kind === "direct" ? saved.model_name : "",
              }),
            },
            {
              key: "gateway",
              label: "Model gateway",
              selected: choice.kind === "gateway",
              onSelect: () => setDraft({
                kind: "gateway",
                address: saved.kind === "gateway" ? saved.gateway_addr : "",
              }),
            },
          ]}
        />
      </div>
      {choice.kind === "gateway" ? <label>
        Gateway address (host:port)
        <TextInput
          placeholder="127.0.0.1:8080"
          value={choice.address}
          autoCorrect="off"
          autoCapitalize="none"
          spellCheck={false}
          onChange={(event) => setDraft({ kind: "gateway", address: event.target.value })}
        />
      </label> : <>
        <label>Provider
          <Select
            aria-label="Provider"
            value={choice.provider}
            options={[
              { value: "anthropic", label: "Anthropic" },
              { value: "openai", label: "OpenAI" },
            ]}
            onValueChange={(provider) => {
              if (provider === "anthropic" || provider === "openai") setDraft({ ...choice, provider });
            }}
          />
        </label>
        <label>Model name
          <TextInput
            placeholder="claude-sonnet-4-5"
            value={choice.model}
            autoCorrect="off"
            autoCapitalize="none"
            spellCheck={false}
            onChange={(event) => setDraft({ ...choice, model: event.target.value })}
          />
          <small className="highbay-muted">Uses the API key in Highbay’s environment; keys are never entered or shown here.</small>
        </label>
      </>}
      <Button type="submit" variant="secondary" disabled={pending || !valid}>
        {pending ? "Saving…" : "Use for next start"}
      </Button>
    </form>
  </section>;
}
