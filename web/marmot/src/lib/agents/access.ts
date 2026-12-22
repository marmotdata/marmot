import { holdsAtRoot, type MyAccess } from '#lib/iam/myAccess.ts';
import type { Agent } from './api';

/** Whether the viewer may read an agent's results and steps: they answer for it, it runs as them, or they may read every agent's. The server decides; this only picks what the page says when it leaves them out. */
export function mayReadResults(
	access: MyAccess,
	agent: Pick<Agent, 'owner_user_id' | 'run_as'> | null,
	userId: string | undefined
): boolean {
	if (holdsAtRoot(access, 'tasks:read')) return true;
	if (!userId || !agent) return false;
	return (
		agent.owner_user_id === userId || (agent.run_as?.type === 'user' && agent.run_as.id === userId)
	);
}
