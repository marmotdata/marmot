import type { StatusState } from '@marmotdata/elements/classes/status-pill.js';
import { m } from '#lib/paraglide/messages.js';
import { GENERIC_WEBHOOK } from './api';
import type {
	ActionSpec,
	PolicySummary,
	ProposalStatus,
	ServedActions,
	AgentApprover
} from './api';

// Words for agents that act: risk, reversibility, proposal states and the action log, said the way a person would. Values the server adds later and this file does not know are shown as the server sent them.

/** The most approvals a binding may ask for, as the server bounds it. */
export const MAX_APPROVALS = 8;
/** Risk 3 is destructive and always needs two people. */
export const RISK_DESTRUCTIVE = 3;

export function riskWords(risk: number): string {
	switch (risk) {
		case 0:
			return m.agents_risk_read();
		case 1:
			return m.agents_risk_bounded();
		case 2:
			return m.agents_risk_costly();
		default:
			return m.agents_risk_destructive();
	}
}

export function reversibilityWords(reversibility: string | undefined): string {
	switch (reversibility) {
		case 'reversible':
			return m.agents_reversible();
		case 'self_healing':
			return m.agents_self_healing();
		case 'irreversible':
			return m.agents_irreversible();
		case 'read_only':
			return m.agents_read_only();
		default:
			return reversibility ?? '';
	}
}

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

export interface ProposalPill {
	state: StatusState;
	label: string;
	live?: boolean;
}

export function proposalPill(status: ProposalStatus | string): ProposalPill {
	switch (status) {
		case 'pending':
			return { state: 'pending', label: m.agents_proposal_pending() };
		case 'approving':
			return { state: 'pending', label: m.agents_proposal_approving() };
		case 'executing':
			return { state: 'running', label: m.agents_proposal_executing(), live: true };
		case 'succeeded':
			return { state: 'succeeded', label: m.agents_proposal_succeeded() };
		case 'failed':
			return { state: 'failed', label: m.agents_proposal_failed() };
		case 'stale':
			return { state: 'stale', label: m.agents_proposal_stale() };
		case 'rejected':
			return { state: 'cancelled', label: m.agents_proposal_rejected() };
		case 'expired':
			return { state: 'historical', label: m.agents_proposal_expired() };
		case 'refused':
			return { state: 'denied', label: m.agents_proposal_refused() };
		case 'undone':
			return { state: 'historical', label: m.agents_proposal_undone() };
		default:
			return { state: 'pending', label: status };
	}
}

/** Whether a change is the kind that may run without approval: below destructive and undoable. */
export function mayRunUnapproved(risk: number, reversibility: string | undefined): boolean {
	return risk > 0 && risk < RISK_DESTRUCTIVE && reversibility === 'reversible';
}

/** The fewest approvals a write may need: none where it may run without approval and the runner asks for none, otherwise what the runner asks for, at least one, and two when it is destructive. */
export function minApprovals(
	risk: number,
	reversibility: string | undefined,
	policyApprovals = 1
): number {
	if (policyApprovals <= 0 && mayRunUnapproved(risk, reversibility)) return 0;
	let n = Math.max(1, policyApprovals);
	if (risk >= RISK_DESTRUCTIVE) n = Math.max(n, 2);
	return n;
}

/** The counts a change's approvals can be set to, from its least. */
export function approvalChoices(least: number): number[] {
	return Array.from({ length: MAX_APPROVALS - least + 1 }, (_, k) => least + k);
}

/** Who approves, by name: "DevEx, Sam". */
export function approverNames(approvers: AgentApprover[] | undefined): string {
	return (approvers ?? []).map((a) => a.name || a.username || a.id).join(', ');
}

/** Why the runner's policy rules an action out, or an empty string when it allows it. */
export function blockedReason(spec: ActionSpec, policy: PolicySummary | undefined): string {
	// A tool that is only switched off can still be chosen: the agent waits until someone switches it on
	if (spec.switched_on === false) return '';
	if (!policy?.tools_allowed) return m.agents_bind_blocked_no_actions();
	const rule = policy.tools?.find((a) => a.name === spec.name);
	if (!rule) return m.agents_bind_blocked_not_in_policy();
	if (spec.risk > 0 && !policy.approval_trust) return m.agents_bind_blocked_no_approvals();
	if (!!rule.read !== (spec.risk === 0)) return m.agents_bind_blocked_disagree();
	return '';
}

/** The manifest entry and policy rule for one action, from a runner's report. */
export function lookupAction(report: ServedActions | undefined, action: string) {
	const spec = report?.manifest?.find((a) => a.name === action);
	const rule = report?.policy?.tools?.find((a) => a.name === action);
	return { spec, rule };
}
