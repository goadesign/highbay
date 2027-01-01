// Owns the exact proposal review shown on Proposal and the Walk.
import { changeRevisionKey, type WorkspaceAddress } from "./domain/journey";
import type { AgreementChoice, AgreementReview, BuildAgreement, ChangeRevision, Operations, StudioSnapshot, WorkspaceOverview } from "./types";
import {
  confirmedEarlierRevisions, confirmBuildAgreements, type ProposalActionNotice, type SavedEarlierAgreement,
} from "./workspace-build-admission";
import {
  addressForBuildTarget, showsOpenBuild, type AddAgreements, type ProposalArrival,
  type SelectedChangeContent, type WorkspaceRequest,
} from "./workspace-route";

export interface ReviewedProposal {
  subject: ChangeRevision;
  title: string;
  review: AgreementReview;
}

interface AgreementGroup {
  current: ReviewedProposal;
  earlier: readonly ReviewedProposal[];
  predecessors: StudioSnapshot["based_on"];
}

export interface AgreementChange extends ChangeRevision {
  title?: string;
  saved?: boolean;
  before?: AgreementReview;
  after?: AgreementReview;
  savedChoices?: readonly AgreementChoice[];
}

interface AgreementAttention {
  phase: "reading" | "retry" | "review" | "shown";
  changes: readonly AgreementChange[];
  next?: AgreementGroup;
  notice?: ProposalActionNotice;
}

interface ProposalReview {
  reviewed: AgreementGroup;
  saved: readonly SavedEarlierAgreement[];
  attention?: AgreementAttention;
}

export interface AgreementReviewAction extends AgreementAttention {
  subject: ChangeRevision;
  disabled: boolean;
  act: () => void;
}

type Confirmation = Operations["confirm_intent"]["request"];
export type AgreementOptions = Pick<Confirmation, "waive_skeptic" | "waive_review_id" | "keep_architecture">;

interface ProposalAgreementHost {
  request: WorkspaceRequest;
  current: () => {
    visit: number;
    address: WorkspaceAddress;
    selected: SelectedChangeContent | null;
    openBuild: WorkspaceOverview["open_build"];
    readFailed: boolean;
  };
  canStart: () => boolean;
  start: (confirmation: Confirmation, addTo: AddAgreements["base"] | undefined) => {
    active: () => boolean;
    from?: DOMRect;
  };
  adding: (visit: number) => void;
  finish: () => void;
  add: (payload: AddAgreements, visit: number) => Promise<void>;
  navigate: (address: WorkspaceAddress, arrival?: ProposalArrival) => void;
  showError: (notice: ProposalActionNotice | null) => void;
  render: () => void;
  refresh: () => Promise<boolean>;
}

// reviewedProposals supplies the requests the page shows before a grouped Agreement.
export function reviewedProposals(snapshot: StudioSnapshot, subject: ChangeRevision, title: string): ReviewedProposal[] {
  const current = snapshot.agreement;
  if (current === undefined) return [];
  return [
    ...snapshot.based_on.flatMap(({ change_id, request_revision, state }) => state.kind === "proposal"
      ? [{ subject: { change_id, request_revision }, title: state.summary, review: state.review }] : []),
    { subject, title, review: current.review },
  ];
}

// proposalOnPage keeps a saved design or a superseded proposal out of the agreement flow.
function proposalOnPage(selected: SelectedChangeContent | null, address: WorkspaceAddress): AgreementGroup | undefined {
  const design = selected?.design;
  if (address.kind !== "change" || address.discover || address.proposal?.saved || selected?.brief.change_id !== address.id ||
    selected.newerProposal !== undefined || design?.snapshot.subject_kind !== "proposal" ||
    (address.proposal !== undefined && address.proposal.revision !== design.revision.request_revision)) return undefined;
  const proposals = reviewedProposals(design.snapshot, {
    change_id: address.id, request_revision: design.revision.request_revision,
  }, design.revision.summary);
  const current = proposals.at(-1);
  if (current !== undefined) return { current, earlier: proposals.slice(0, -1), predecessors: design.snapshot.based_on };
}

// sameProposal compares the exact request and revision selected by the person.
function sameProposal(left: ChangeRevision | undefined, right: ChangeRevision | undefined): boolean {
  return left !== undefined && right !== undefined && changeRevisionKey(left) === changeRevisionKey(right);
}

// changedAgreements compares the server-authored review the person saw with
// the next one, including changes within the same proposal revision.
function changedAgreements(before: AgreementGroup, after: AgreementGroup): AgreementChange[] {
  const previous = new Map([...before.earlier, before.current].map((proposal) => [proposal.subject.change_id, proposal]));
  const latest = new Map([...after.earlier, after.current].map((proposal) => [proposal.subject.change_id, proposal]));
  const saved = new Set(after.predecessors.flatMap(({ change_id, state }) => state.kind === "agreed"
    ? [changeRevisionKey({ change_id, request_revision: state.agreed_revision })] : []));
  const priorRefs = new Map(before.current.review.predecessors.map((ref) => [ref.change_id, ref]));
  const nextRefs = [...after.current.review.predecessors, after.current.subject];
  return nextRefs.flatMap((ref) => {
    const oldProposal = previous.get(ref.change_id), newProposal = latest.get(ref.change_id);
    if (sameProposal(oldProposal?.subject ?? priorRefs.get(ref.change_id), ref) &&
      JSON.stringify(oldProposal?.review) === JSON.stringify(newProposal?.review)) return [];
    return [{ ...ref, title: newProposal?.title ?? oldProposal?.title,
      saved: saved.has(changeRevisionKey(ref)), before: oldProposal?.review, after: newProposal?.review }];
  });
}

// confirmationFor sends the exact values shown, with the user's explicit choices
// about Architecture and the Skeptic supplied by the Agree control.
function confirmationFor({ subject, review }: ReviewedProposal, options?: AgreementOptions): Confirmation {
  return {
    ...subject,
    reviewed_predecessors: review.predecessors,
    reviewed_choices: review.choices,
    reviewed_removals: review.removals,
    answers: Object.fromEntries(review.answers.map(({ question_id, answer }) => [question_id, answer])),
    examples: review.examples,
    ...options,
  };
}

// createProposalAgreement keeps a background snapshot from becoming consent.
export function createProposalAgreement(host: ProposalAgreementHost) {
  let state: ProposalReview | undefined;

  function observe(selected: SelectedChangeContent | null, address: WorkspaceAddress) {
    const next = proposalOnPage(selected, address);
    if (next === undefined) return;
    if (state === undefined || !sameProposal(state.reviewed.current.subject, next.current.subject)) {
      state = { reviewed: next, saved: [] };
      return;
    }
    const attention = state.attention;
    if (attention?.phase === "reading" || attention?.phase === "retry") return;
    const changes = changedAgreements(state.reviewed, next);
    if (changes.length > 0) state.attention = { phase: "review", changes, next, notice: attention?.notice };
    else if (attention?.phase !== "shown") state.attention = undefined;
  }

  function move(address: WorkspaceAddress) {
    const opened = address.kind === "change" && address.proposal !== undefined && !address.proposal.saved
      ? { change_id: address.id, request_revision: address.proposal.revision } : undefined;
    if (!sameProposal(state?.reviewed.current.subject, opened)) state = undefined;
    else if (state?.attention?.phase === "reading") state.attention = { ...state.attention, phase: "retry" };
  }

  function action(): AgreementReviewAction | undefined {
    const current = state;
    const attention = current?.attention;
    if (current === undefined || attention === undefined) return undefined;
    const { visit, readFailed } = host.current();
    return {
      ...attention, subject: current.reviewed.current.subject,
      disabled: attention.phase === "reading" || (readFailed && attention.phase === "review"),
      act: () => {
        const page = host.current();
        if (page.visit !== visit || state !== current || current.attention !== attention) return;
        if ((attention.phase === "review" && !page.readFailed || attention.phase === "retry") && attention.next !== undefined) {
          void showUpdatedChoices(current, attention, attention.next, visit);
        } else if (attention.phase === "retry" && attention.notice !== undefined) {
          void reread(current, visit, attention.notice);
        }
      },
    };
  }

  // Open the exact saved earlier revisions the refreshed review names. These
  // reads are for display only. The reviewed group still supplies confirmation.
  async function showUpdatedChoices(current: ProposalReview, attention: AgreementAttention, next: AgreementGroup, visit: number) {
    let reading = attention;
    let changes: readonly (AgreementChange | undefined)[] = attention.changes;
    if (attention.changes.some(({ saved }) => saved)) {
      reading = { ...attention, phase: "reading" };
      current.attention = reading;
      host.render();
      changes = await Promise.all(attention.changes.map(async (change) => {
        if (!change.saved) return change;
        const { change_id, request_revision } = change;
        const read = await host.request("get_studio_snapshot", { change_id, request_revision });
        if (!read.ok || read.result.subject_kind !== "confirmed" ||
          read.result.change_id !== change_id || read.result.request_revision !== request_revision) return;
        const answers = new Map(read.result.decision_answers.map((answer) => [answer.decision_key, answer]));
        const savedChoices = read.result.decisions.flatMap(({ key, prompt }) => {
          const answer = answers.get(key);
          return answer?.status === "confirmed" ? [{
            decision_key: key, question: prompt, answer: answer.answer, commitment: answer.commitment,
          }] : [];
        });
        return { ...change, savedChoices };
      }));
    }
    const page = host.current();
    if (page.visit !== visit || state !== current || current.attention !== reading) return;
    const latest = proposalOnPage(page.selected, page.address);
    if (page.readFailed || latest === undefined || changes.some((change) => change === undefined)) {
      current.attention = { ...reading, phase: "retry" };
    } else if (changedAgreements(next, latest).length > 0) {
      const pending = changedAgreements(current.reviewed, latest);
      current.attention = pending.length > 0 ? { phase: "review", changes: pending, next: latest, notice: attention.notice } : undefined;
    } else {
      current.reviewed = next;
      current.attention = { ...attention, phase: "shown", changes: changes.filter((change) => change !== undefined) };
    }
    host.render();
  }

  async function reread(current: ProposalReview, visit: number, notice: ProposalActionNotice) {
    const reading: AgreementAttention = { phase: "reading", changes: [], notice };
    current.attention = reading;
    host.render();
    const refreshed = await host.refresh();
    const page = host.current();
    if (page.visit !== visit) return;
    const next = proposalOnPage(page.selected, page.address);
    if (refreshed && !page.readFailed && !sameProposal(next?.current.subject, current.reviewed.current.subject)) {
      if (state === current && current.attention === reading) current.attention = undefined;
      host.showError(notice);
      host.render();
      return;
    }
    if (state !== current || current.attention !== reading) return;
    if (!refreshed || page.readFailed) {
      current.attention = { ...reading, phase: "retry" };
    } else if (next !== undefined) {
      const changes = changedAgreements(current.reviewed, next);
      current.attention = changes.length > 0 ? { phase: "review", changes, next, notice } : undefined;
      if (changes.length === 0) host.showError(notice);
    }
    host.render();
  }

  // A background refresh can select a newer revision before React redraws
  // the Agree button. The press still belongs to the revision it showed.
  async function agree(
    options: AgreementOptions, addTo: AddAgreements["base"] | undefined,
    approved: readonly BuildAgreement[], subject: ChangeRevision,
  ) {
    const opened = host.current();
    observe(opened.selected, opened.address);
    const pressed = state;
    if (!host.canStart() || opened.readFailed || pressed === undefined ||
      !sameProposal(subject, pressed.reviewed.current.subject) ||
      proposalOnPage(opened.selected, opened.address) === undefined ||
      (pressed.attention !== undefined && pressed.attention.phase !== "shown")) return;
    const { visit } = opened;
    const { current, earlier } = pressed.reviewed;
    const payload = confirmationFor(current, options);
    const pending = earlier.map((proposal) => ({ confirmation: confirmationFor(proposal), title: proposal.title }));
    const known = new Set([...approved, ...pressed.saved].map(changeRevisionKey));
    const ready = payload.reviewed_predecessors.filter((ref) => known.has(changeRevisionKey(ref)));
    const { active, from } = host.start(payload, addTo);
    host.showError(null);
    host.render();
    let refreshAfter = true;
    let conflict: ProposalActionNotice | undefined;
    try {
      const saved = await confirmBuildAgreements(host.request, payload, ready, pending, active);
      if (saved === undefined || !active()) return;
      if ("reload" in saved) { refreshAfter = false; return; }
      if ("message" in saved) {
        const notice: ProposalActionNotice = {
          ...saved, build: addTo?.kind === "current_target" ? "update" : addTo === undefined ? undefined : "start",
        };
        const previous = saved.savedEarlier ?? [];
        if (previous.length > 0) {
          pressed.saved = [...pressed.saved, ...previous];
          const acknowledged = new Set(previous.map(({ proposal }) => changeRevisionKey(proposal)));
          const align = (proposal: ReviewedProposal): ReviewedProposal => ({
            ...proposal, review: { ...proposal.review,
              predecessors: confirmedEarlierRevisions(proposal.review.predecessors, previous) },
          });
          pressed.reviewed = {
            ...pressed.reviewed,
            current: align(current),
            earlier: earlier.filter(({ subject }) => !acknowledged.has(changeRevisionKey(subject))).map(align),
          };
        }
        if (saved.conflict !== undefined && state === pressed) conflict = notice;
        else if (host.current().visit === visit) host.showError(notice);
        return;
      }
      const { agreements } = saved;
      if (addTo !== undefined) {
        host.adding(visit);
        await host.add({ agreements, base: addTo }, visit);
        return;
      }
      const { address, openBuild } = host.current();
      if (host.current().visit === visit && !showsOpenBuild(address, openBuild)) {
        const agreement = agreements[agreements.length - 1];
        const members = openBuild?.target_progress?.target.agreements ?? (openBuild === undefined ? undefined : [openBuild]);
        if (members !== undefined) {
          host.navigate(addressForBuildTarget(members), {
            kind: "agreed", changeID: agreement.change_id, revision: agreement.request_revision, from,
          });
        } else {
          host.navigate({ kind: "change", id: agreement.change_id, proposal: { revision: agreement.request_revision } });
        }
      }
    } finally {
      host.finish();
      if (host.current().visit === visit && refreshAfter) {
        if (conflict !== undefined && state === pressed) await reread(pressed, visit, conflict);
        else await host.refresh();
      } else host.render();
    }
  }

  return { observe, move, reset: () => { state = undefined; }, action, agree };
}
