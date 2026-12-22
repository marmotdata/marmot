import { m } from '#lib/paraglide/messages.js';
import type { Agent } from './api.ts';

// Whose access an agent uses and who it belongs to, said before a save changes either.

type Owned = Pick<Agent, 'owner' | 'run_as' | 'takeover'>;

export function ownerName(agent: Pick<Agent, 'owner'>): string {
	return agent.owner?.name || agent.owner?.id || '';
}

/** "Runs with alice's access". */
export function accessWords(agent: Pick<Agent, 'run_as' | 'owner'>): string {
	const runAs = agent.run_as;
	// The owner's own name reads better than the username they sign in with
	const own = runAs?.type === 'user' && runAs.id === agent.owner?.id ? agent.owner.name : '';
	const name = own || runAs?.name || runAs?.id;
	return name ? m.agents_access_named({ name }) : m.agents_access_unknown();
}

/** What saving would do to who the agent belongs to and whose access it uses. Empty when it would do neither. */
export function takeoverWords(agent: Owned): string {
	const next = agent.takeover;
	if (!next) return '';
	const to = next.owner.name || next.owner.id;
	const from = ownerName(agent);
	const parts = [
		next.run_as.type === next.owner.type && next.run_as.id === next.owner.id
			? m.agents_takeover_access({ to })
			: m.agents_takeover_same_access({ to, access: next.run_as.name || next.run_as.id })
	];
	if (from) parts.push(m.agents_takeover_from({ from }));
	return parts.join(' ');
}
