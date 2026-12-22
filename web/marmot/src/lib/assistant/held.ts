import type { Change } from '#lib/changes/api.ts';
import type { Action } from './api.ts';

// What Marmot asks for in chat through tools beside its own API, such as a change through a plugin's tool. The card is drawn from the action's details, which the server works out for the person looking each time the conversation is read.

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
