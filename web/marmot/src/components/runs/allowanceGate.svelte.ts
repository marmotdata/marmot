// Asks a pipeline's owner, once and at save time, to allow the private endpoints, Unix sockets and local paths its settings point a community plugin at, so a scheduled run never stops to ask. The first save shows what needs allowing; the second records the allowance and goes ahead.
import {
	allowanceNeeds,
	confirmAllowances,
	isCommunityId,
	type AllowanceNeed,
	type AllowanceNeeds
} from '#lib/plugins/community.ts';

/** The needs the owner can allow: endpoints only when the operator lets pipelines reach private ones. */
export function allowable(needs: AllowanceNeeds): AllowanceNeed[] {
	return needs.needs.filter((n) => n.kind === 'path' || needs.private_hosts_allowed);
}

export class AllowanceGate {
	/** What is waiting for the owner's answer, shown inline above the save button. */
	needs = $state<AllowanceNeeds | null>(null);

	/** Forgets a shown question, after the settings or the name changed. */
	reset() {
		this.needs = null;
	}

	/** Resolves true when saving can go ahead: nothing needs allowing, or the owner has seen the question and saved again. */
	async check(
		pipeline: string,
		pluginId: string,
		config: Record<string, unknown>
	): Promise<boolean> {
		if (!isCommunityId(pluginId)) return true;
		if (this.needs) {
			const allow = allowable(this.needs);
			if (allow.length > 0) await confirmAllowances(pipeline, pluginId, allow);
			this.needs = null;
			return true;
		}
		try {
			const res = await allowanceNeeds(pipeline, pluginId, config);
			if (res.needs.length > 0) {
				this.needs = res;
				return false;
			}
		} catch {
			// Without an answer the run itself says what it needs and offers the same question
		}
		return true;
	}
}
