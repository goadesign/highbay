// The trial shows services only after Highbay observes the selected candidate running.
import React, { useState } from "react";
import { channelMessageContent, rewriteTeamMentions } from "../../domain/conversation";
import type { LiveTargetStatus, LiveTargetTrialRef, ModelConnection, Operations, TeamMessage } from "../../types";
import { Button, LinkButton, ModalDialog, Select, Textarea, TextInput } from "../../ui";

type TrialProvider = NonNullable<Operations["configure_model"]["request"]["provider"]>;
type ModelDraft = { kind: "direct"; provider: TrialProvider; model: string } |
  { kind: "gateway"; address: string };

interface LiveTrialDialogProps {
  selection: LiveTargetTrialRef;
  live?: LiveTargetStatus;
  nextModel?: ModelConnection;
  recentMessages?: readonly TeamMessage[];
  fromBuild: boolean;
  checking: boolean;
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
  selection, live, nextModel, recentMessages, fromBuild, checking, pending, error, notice,
  onClose, onOpenChannel, onAsk, onStop, onConfigure,
}: LiveTrialDialogProps) {
  const [serviceKey, setServiceKey] = useState("");
  const [words, setWords] = useState("");
  const [askedAfterSeq, setAskedAfterSeq] = useState<number>();
  const observed = live?.live_target;
  const running = observed?.state === "running" && observed.candidate_commit === selection.candidate_commit ? observed : undefined;
  const services = running?.services ?? [];
  const service = services.find((item) => item.service_key === serviceKey);
  const requestedSubject = service?.service_key;
  const preparing = observed?.state === "starting" && observed.candidate_commit === selection.candidate_commit;
  const askingStart = observed !== undefined && running === undefined && observed.state !== "not_confirmed_stopped" && !preparing;
  const builderReply = askedAfterSeq === undefined ? undefined : [...(recentMessages ?? [])].reverse().find(
    (message) => message.sender_role === "builder" && message.seq > askedAfterSeq,
  );
  const sendRequest = (text: string, subject?: string) => {
    const latestSeq = recentMessages?.at(-1)?.seq ?? 0;
    return onAsk(text, subject).then((ok) => {
      if (ok) setAskedAfterSeq(latestSeq);
      return ok;
    });
  };

  return <ModalDialog id="live-trial" open title={fromBuild ? "Try running services" : "Try it first"} onClose={onClose}>
    <div className="trial-content">
      {error === undefined ? null : <p className="workspace-error" role="alert">{error}</p>}
      {notice === undefined ? null : <p role="status">{notice}</p>}
      {builderReply === undefined ? null : (
        <p role="status"><strong>Builder</strong> · {rewriteTeamMentions(channelMessageContent(builderReply.text).prose, builderReply.mentions) || "Replied in Project channel."}</p>
      )}
      {onOpenChannel === undefined || (askedAfterSeq === undefined && notice === undefined) ? null : (
        <LinkButton variant="text" onClick={onOpenChannel}>Open Project channel</LinkButton>
      )}
      {observed === undefined && error === undefined ? <p role="status">Checking what is running…</p> : null}
      {observed?.state === "not_confirmed_stopped" ? <p role="alert">{observed.message}</p> : null}
      {preparing ? <p role="status">This result is starting.</p> : null}
      {running === undefined ? null : <>
        {checking
          ? <p>The assembled build is running locally{running.environment === undefined ? "" : ` (${running.environment})`} while verification continues.</p>
          : <p>The verified result is running locally{running.environment === undefined ? "" : ` (${running.environment})`}.</p>}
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
          if (pending || words.trim() === "") return;
          const sent = words;
          void sendRequest(sent, requestedSubject).then((ok) => { if (ok) setWords((current) => current === sent ? "" : current); });
        }}>
          {services.length < 2 ? null : <label>
            Service
            <Select value={requestedSubject ?? ""} onChange={(event) => setServiceKey(event.target.value)}>
              <option value="">Any service</option>
              {services.map((item) => <option key={item.service_key} value={item.service_key}>{item.service_key}</option>)}
            </Select>
          </label>}
          <label>
            Ask a Builder to try something and report back
            <Textarea value={words} onChange={(event) => setWords(event.target.value)} rows={3} />
          </label>
          <Button type="submit" variant="primary" disabled={pending || words.trim() === ""}>Ask Builder</Button>
        </form>
        <Button variant="ghost" disabled={pending} onClick={() => onStop(running.candidate_commit)}>Stop running result</Button>
      </>}
      {askingStart ? <>
        {observed.state === "running" ? <p>A different result is running.</p>
          : observed.state === "ended" ? <p>{observed.message}</p>
          : observed.state === "starting" ? <p>Another result is starting.</p>
          : <p>The result isn’t running.</p>}
        <Button variant="primary" disabled={pending} onClick={() => void sendRequest("Start this result so I can try it.")}>
          Ask a Builder to start it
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
    : saved.kind === "gateway" ? saved.gateway_addr : `${saved.provider} · ${saved.model_name}`;
  const currentLabel = current === undefined ? undefined : current.kind === "none" ? "No model configured"
    : current.kind === "gateway" ? current.gateway_addr : `${current.provider} · ${current.model_name}`;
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
      <label>Connection
        <Select value={choice.kind} onChange={(event) => {
          if (event.target.value === "direct") setDraft({ kind: "direct", provider: saved.kind === "direct" ? saved.provider : "anthropic",
            model: saved.kind === "direct" ? saved.model_name : "" });
          if (event.target.value === "gateway") setDraft({ kind: "gateway", address: saved.kind === "gateway" ? saved.gateway_addr : "" });
        }}>
          <option value="direct">Provider</option><option value="gateway">Model gateway</option>
        </Select>
      </label>
      {choice.kind === "gateway" ? <label>
        Gateway address (host:port)
        <TextInput placeholder="127.0.0.1:8080" value={choice.address} onChange={(event) => setDraft({ kind: "gateway", address: event.target.value })} />
      </label> : <>
        <label>Provider
          <Select value={choice.provider} onChange={(event) => {
            const provider = event.target.value;
            if (provider === "anthropic" || provider === "openai") setDraft({ ...choice, provider });
          }}>
            <option value="anthropic">Anthropic</option><option value="openai">OpenAI</option>
          </Select>
        </label>
        <label>Model name
          <TextInput placeholder="claude-sonnet-4-5" value={choice.model} onChange={(event) => setDraft({ ...choice, model: event.target.value })} />
          <small className="highbay-muted">Uses the API key in Highbay’s environment; keys are never entered or shown here.</small>
        </label>
      </>}
      <Button type="submit" variant="secondary" disabled={pending || !valid}>Use for next start</Button>
    </form>
  </section>;
}
