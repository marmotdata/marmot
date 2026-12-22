import { m } from '#lib/paraglide/messages.js';
import { GENERIC_WEBHOOK } from './api.ts';
import type { AgentApprover, AgentProposal, ServedActions } from './api.ts';
import type { Change } from '#lib/changes/api.ts';
import { phaseOf, pillOf, type Pill } from '#lib/changes/view.ts';

// Words for agents that act: risk, reversibility, proposal states and the action log, said the way a person would. Values the server adds later and this file does not know are shown as the server sent them.

/** The most approvals a binding may ask for, as the server bounds it. */
export const MAX_APPROVALS = 8;
/** Risk 3 is destructive and always needs two people. */
export const RISK_DESTRUCTIVE = 3;

/** How an alerting system sends an alert source's secret, in words. */
export function alertAuthWords(provider: string | undefined): string {
	switch (provider) {
		case 'alertmanager':
			return m.agents_webhook_auth_alertmanager();
		case 'grafana':
			return m.agents_webhook_auth_grafana();
		case 'datadog':
			return m.agents_webhook_auth_datadog();
		case GENERIC_WEBHOOK:
			return m.agents_webhook_auth_generic();
		default:
			return '';
	}
}

/** A change's state in the same words as its own page. */
export function proposalPill(p: Pick<AgentProposal, 'status' | 'outcome_unknown'>): Pill {
	return pillOf(phaseOf({ ...p, can: { approve: { allowed: false } } } as Change), {
		approvals: []
	});
}

/** The counts a change's approvals can be set to, from its least. */
export function approvalChoices(least: number): number[] {
	return Array.from({ length: MAX_APPROVALS - least + 1 }, (_, k) => least + k);
}

/** Who approves, by name: "DevEx, Sam". */
export function approverNames(approvers: AgentApprover[] | undefined): string {
	return (approvers ?? []).map((a) => a.name || a.username || a.id).join(', ');
}

/** The manifest entry and policy rule for one action, from a runner's report. */
export function lookupAction(report: ServedActions | undefined, action: string) {
	const spec = report?.manifest?.find((a) => a.name === action);
	const rule = report?.policy?.tools?.find((a) => a.name === action);
	return { spec, rule };
}
