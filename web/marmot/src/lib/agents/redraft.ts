import { timeZone } from '#lib/utils/timeZone.ts';
import { ApiError } from '#lib/stores/toast.ts';
import { AgentFieldsError, draftAgent } from './api.ts';
import {
	draftFromProposal,
	inputFromDraft,
	sentence,
	type DraftBinding,
	type AgentDraft
} from './draft.ts';
import { changedSteps, type StepPart } from './steps.ts';
import type { AgentDraftProposal } from './api.ts';

// Drafting an agent again from its changed words, starting from the agent as it stands: the model proposes the whole agent again, and what the person chose themselves (its name, who approves each change, who it runs as and its limits) carries over wherever it still applies.

/** Guidance is capped by the server; answers and the person's own words share it. */
const GUIDANCE_MAX = 1000;

// What a person can put right or wait out, so it is said where they wrote; other failures leave them to set the agent up themselves
const FOR_THE_PERSON = new Set([
	'invalid',
	'secret_refused',
	'rate_limited',
	'busy',
	'no_model',
	'no_default',
	'context_too_small',
	'not_a_request',
	'model_unavailable',
	'model_failed'
]);

/** Why a draft was refused, when the person can do something about it, and otherwise nothing. */
export function draftRefusal(err: unknown): string {
	if (!(err instanceof ApiError)) return '';
	const theirs = err.code ? FOR_THE_PERSON.has(err.code) : err.status === 400 || err.status === 429;
	if (!theirs) return '';
	return err instanceof AgentFieldsError && err.fields[0]
		? sentence(err.fields[0].message)
		: err.message;
}

/** A question the draft asked, with the person's answer. */
export interface DraftAnswer {
	question: string;
	answer: string;
}

/** The person's answers, then their own words, newest kept when they do not all fit. */
export function guidanceText(answers: DraftAnswer[], extra = ''): string {
	const lines = [...answers.map((a) => `${a.question} ${a.answer}`), extra.trim()].filter(Boolean);
	let out = lines.join('\n');
	while (out.length > GUIDANCE_MAX && lines.length > 1) {
		lines.shift();
		out = lines.join('\n');
	}
	return out.slice(-GUIDANCE_MAX);
}

function sameTool(a: DraftBinding, b: DraftBinding): boolean {
	return a.source === b.source && a.action === b.action;
}

/** The new draft with the choices the person made on the old one, where they still apply. */
export function keepChoices(was: AgentDraft, next: AgentDraft): AgentDraft {
	return {
		...next,
		name: was.name.trim() || next.name,
		description: was.description,
		enabled: was.enabled,
		runAs: was.runAs,
		serviceAccountId: was.serviceAccountId,
		limits: { ...was.limits },
		sources: [...was.sources],
		tableJob: was.tableJob,
		tables: was.tables,
		modelConnectionId: was.modelConnectionId || next.modelConnectionId,
		planningModelId: was.planningModelId,
		fallbackModelId: was.fallbackModelId,
		monthlyLimit: was.monthlyLimit,
		reportsTo: was.reportsTo ?? next.reportsTo,
		actions: next.actions.map((binding) => {
			// Approvers the new words name stand; otherwise the change keeps who approved it before
			const old = was.actions.find((b) => sameTool(b, binding));
			if (!old || binding.risk === 0 || binding.approvers.length || !old.approvers.length)
				return binding;
			return { ...binding, approvals: old.approvals, approvers: [...old.approvers] };
		})
	};
}

export interface Redrafted {
	draft: AgentDraft;
	proposal: AgentDraftProposal;
	/** The steps whose content changed. */
	updated: StepPart[];
}

/** Drafts the agent again from its words as they now stand, starting from the agent as it is. was is its words before the person changed them, so that only what they changed changes. */
export async function redraft(
	draft: AgentDraft,
	was: string,
	answers: DraftAnswer[]
): Promise<Redrafted> {
	const input = inputFromDraft(draft);
	const proposal = await draftAgent({
		description: draft.prompt.trim(),
		guidance: guidanceText(answers) || undefined,
		time_zone: timeZone() || undefined,
		current: { name: input.name, prompt: was, trigger: input.trigger, actions: input.actions }
	});
	const next = keepChoices(draft, draftFromProposal(proposal));
	return { draft: next, proposal, updated: changedSteps(draft, next) };
}
