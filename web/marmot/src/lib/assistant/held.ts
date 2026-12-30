import type { Change } from '#lib/changes/api.ts';
import type { AgentDraftProposal } from '#lib/agents/api.ts';
import type { Action } from './api.ts';

// What Marmot asks for in chat through tools beside its own API: a change through a plugin's tool and an agent it drafted. Their cards are drawn from the action's details, which the server works out for the person looking each time the conversation is read.

/** An agent's draft as its card has it, or the agent once it was saved. */
export interface DraftDetails {
	kind: 'agent_draft';
	/** Names what saving does. Saving sends it back, so nobody saves a draft they were not shown. */
	version?: string;
	edit_url?: string;
	draft?: Partial<AgentDraftProposal>;
	/** It would be saved paused, until what it needs is switched on. */
	saves_paused?: boolean;
	/** Why saving it as it is would be refused. */
	does_not_save?: string;
	agent?: { id: string; name: string; url: string; enabled: boolean; run_id?: string };
}

/** A change through a plugin's tool, kept outside the conversation: a new message leaves it waiting and someone else may decide it. */
export const isToolChange = (action: Pick<Action, 'stays' | 'ref'>): boolean =>
	!!action.stays && !!action.ref;

/** The change as it stood when the conversation was read, or nothing when it is gone or not this person's to see. */
export function toolChange(action: Pick<Action, 'details'>): Change | undefined {
	const details = action.details as Change | undefined;
	return details?.can ? details : undefined;
}

/** The change's own id. The ref names the set of tools it came from before a colon, such as tools:3f2a…. */
export const changeId = (action: Pick<Action, 'ref' | 'details'>): string =>
	toolChange(action)?.id ?? (action.ref ?? '').replace(/^[^:]*:/, '');

/** The conversation's cards once the person says something new. The server lets go of what still waits for them and tells nobody, except of what is kept outside the conversation. */
export function movedOn(actions: Record<string, Action>): Record<string, Action> {
	return Object.fromEntries(
		Object.entries(actions).map(([id, a]) => [
			id,
			a.status === 'pending' && !a.stays ? { ...a, status: 'dismissed' as const } : a
		])
	);
}

export const isAgentDraft = (action: Pick<Action, 'operation'>): boolean =>
	action.operation === 'draft_agent';

export type DraftState =
	/** It waits for the person. */
	| 'open'
	/** It became an agent, here or on its own page. */
	| 'saved'
	/** It was turned down, or a newer message moved on from it. */
	| 'closed'
	/** It is no longer kept. */
	| 'lapsed'
	/** It was saved, and its agent was deleted since. */
	| 'deleted';

/** How a drafted agent stands. An agent wins over the action's own status, which stays pending when the draft was saved from its page. */
export function draftState(action: Pick<Action, 'status' | 'details'>): DraftState {
	const details = action.details as DraftDetails | undefined;
	if (details?.agent) return 'saved';
	if (action.status === 'done') return 'deleted';
	if (action.status === 'expired') return 'lapsed';
	if (action.status !== 'pending') return 'closed';
	return details?.draft && details.version ? 'open' : 'lapsed';
}
