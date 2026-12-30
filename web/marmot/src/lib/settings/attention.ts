import { writable } from 'svelte/store';
import { fetchApi } from '#lib/api.ts';
import { m } from '#lib/paraglide/messages.js';
import { getLocale } from '#lib/paraglide/runtime.js';
import { holdsAtRoot, type MyAccess } from '#lib/iam/myAccess.ts';
import { visibleItems } from '#lib/settings/sections.ts';
import { listServiceAccounts, listAPIKeys } from '#lib/serviceaccounts/api.ts';
import type { ServiceAccount } from '#lib/serviceaccounts/types.ts';
import { getLocalRunner } from '#lib/changes/api.ts';
import { getSignInSettings, listGroupMappings, listSSOProviders } from '#lib/sso/api.ts';

// The things an administrator should look at: what has already broken and what is about to. The Settings overview lists them and the gear in the top bar counts them, so both read from these checks and cannot disagree.

const SOON_MS = 7 * 24 * 3_600_000;
// Reading each service account's keys is one request per account, so the check only runs where that stays cheap
const KEY_CHECK_LIMIT = 20;
// The gear re-checks at most this often, rather than on every navigation
const COUNT_TTL_MS = 5 * 60_000;

/** danger has broken, warning is about to, info is worth setting up but breaks nothing. */
export type AttentionTone = 'warning' | 'danger' | 'info';

export interface Attention {
	id: string;
	tone: AttentionTone;
	title: string;
	detail?: string;
	pill: string;
	/** The button that fixes it, a verb and an object such as "Rotate key". */
	action: string;
	href: string;
}

export type AttentionCheck = () => Promise<Attention[]>;

function relative(iso: string): string {
	const diff = new Date(iso).getTime() - Date.now();
	const rtf = new Intl.RelativeTimeFormat(getLocale(), { numeric: 'auto' });
	const hours = Math.round(diff / 3_600_000);
	if (Math.abs(hours) < 24) return rtf.format(hours, 'hour');
	return rtf.format(Math.round(diff / 86_400_000), 'day');
}

async function keyRows(accounts: ServiceAccount[], now: number): Promise<Attention[]> {
	const active = accounts.filter((a) => a.active);
	if (active.length === 0 || active.length > KEY_CHECK_LIMIT) return [];
	const lists = await Promise.all(
		active.map((a) => listAPIKeys(a.id).then((keys) => ({ account: a, keys })))
	);
	const rows: Attention[] = [];
	for (const { account, keys } of lists) {
		for (const key of keys) {
			if (!key.expires_at) continue;
			const left = new Date(key.expires_at).getTime() - now;
			if (left > SOON_MS) continue;
			const expired = left <= 0;
			rows.push({
				id: `key-${key.id}`,
				tone: expired ? 'danger' : 'warning',
				title: expired
					? m.settings_attention_key_expired({ key: key.name, account: account.name })
					: m.settings_attention_key_expiring({ key: key.name, account: account.name }),
				detail: expired
					? m.settings_attention_key_expired_detail({ when: relative(key.expires_at) })
					: m.settings_attention_key_expiring_detail({ when: relative(key.expires_at) }),
				pill: expired ? m.settings_attention_pill_expired() : m.settings_attention_pill_expiring(),
				action: m.settings_attention_action_rotate_key(),
				href: `/settings/service-accounts/${account.id}`
			});
		}
	}
	return rows;
}

async function pipelineRows(): Promise<Attention[]> {
	const res = await fetchApi('/ingestion/schedules?limit=200');
	if (!res.ok) throw new Error('schedules');
	const body: {
		schedules?: {
			id: string;
			name: string;
			last_run_status?: string;
			last_run_at?: string;
		}[];
	} = await res.json();
	return (body.schedules ?? [])
		.filter((p) => p.last_run_status === 'failed')
		.map((p): Attention => ({
			id: `pipeline-${p.id}`,
			tone: 'danger',
			title: m.settings_attention_pipeline_failed({ name: p.name }),
			detail: p.last_run_at
				? m.settings_attention_pipeline_failed_detail({ when: relative(p.last_run_at) })
				: undefined,
			pill: m.settings_attention_pill_failed(),
			action: m.settings_attention_action_open_pipeline(),
			href: `/runs/${encodeURIComponent(p.id)}`
		}));
}

async function ssoRows(): Promise<Attention[]> {
	const providers = await listSSOProviders();
	if (providers.length > 0) return [];
	return [
		{
			id: 'sso',
			tone: 'warning',
			title: m.settings_attention_sso_missing(),
			detail: m.settings_attention_sso_missing_detail(),
			pill: m.settings_attention_pill_setup(),
			action: m.settings_attention_action_open_authentication(),
			href: '/settings/authentication'
		}
	];
}

// Members who join through single sign-on land in no team unless a group mapping or the default team puts them in one, and then they get no team notifications
async function unmappedTeamRows(): Promise<Attention[]> {
	const providers = (await listSSOProviders()).filter((p) => p.enabled !== false);
	if (providers.length === 0) return [];
	const [settings, mappings] = await Promise.all([getSignInSettings(), listGroupMappings()]);
	if (settings.default_team_id || mappings.some((g) => g.team_id)) return [];
	return [
		{
			id: 'sso-unmapped-teams',
			tone: 'info',
			title: m.settings_attention_unmapped_teams(),
			detail: m.settings_attention_unmapped_teams_detail(),
			pill: m.settings_attention_pill_not_set(),
			action: m.settings_attention_action_add_mapping(),
			href: '/settings/authentication'
		}
	];
}

const RUNNER_STOPPED = new Set(['needs_encryption_key', 'policy_invalid', 'pooler']);

// A fault in the runner's record is kept for good, so it counts for a week and stays on the Plugins page after that
async function runnerRows(now: number): Promise<Attention[]> {
	const runner = await getLocalRunner();
	const row = {
		tone: 'danger' as const,
		pill: m.settings_attention_pill_failed(),
		action: m.settings_attention_action_open_tools(),
		href: '/settings/plugins?tab=tools'
	};
	const rows: Attention[] = [];
	if (RUNNER_STOPPED.has(runner.status)) {
		rows.push({
			...row,
			id: 'runner-stopped',
			title: m.settings_attention_runner_stopped(),
			detail: runner.message
		});
	}
	for (const [i, p] of runner.problems.entries()) {
		rows.push({
			...row,
			id: `runner-problem-${i}`,
			title: m.settings_attention_runner_problem({ name: p.pipeline }),
			detail: p.message
		});
	}
	const fault = runner.audit_faults.findLast(
		(f) => now - new Date(f.found).getTime() < 7 * 24 * 3_600_000
	);
	if (fault) {
		rows.push({
			...row,
			id: 'runner-fault',
			title: m.settings_attention_runner_fault(),
			detail: m.settings_attention_runner_fault_detail({ when: relative(fault.found) })
		});
	}
	return rows;
}

/** The checks the caller may run. Pass the service account list when it has already been asked for, so it is not fetched twice. */
export function attentionChecks(
	access: MyAccess,
	opts: { accounts?: Promise<ServiceAccount[]> } = {}
): AttentionCheck[] {
	const now = Date.now();
	const visible = new Set(visibleItems(access).map((i) => i.id));
	const checks: AttentionCheck[] = [];

	if (visible.has('service-accounts')) {
		checks.push(() => (opts.accounts ?? listServiceAccounts()).then((list) => keyRows(list, now)));
	}
	if (holdsAtRoot(access, 'ingestion:view') || holdsAtRoot(access, 'ingestion:manage')) {
		checks.push(pipelineRows);
	}
	if (holdsAtRoot(access, 'tool:manage')) checks.push(() => runnerRows(now));
	if (visible.has('authentication')) {
		checks.push(ssoRows, unmappedTeamRows);
	}
	return checks;
}

/** How many critical things there are, which is what the gear's dot counts: what has already broken lights it, while what is only about to break stays on the overview. */
export function attentionCount(rows: Attention[]): number {
	return rows.filter((r) => r.tone === 'danger').length;
}

/** The count behind the dot on the Settings gear; 0 until checked and when nothing needs attention. */
export const settingsAttention = writable(0);

/** Every row the last full check found, so the Settings sub-navigation can count what each section needs without running the checks again. */
export const settingsAttentionRows = writable<Attention[]>([]);

/** Publishes a finished set of rows to the gear and the sub-navigation together, so they never disagree. */
export function publishAttention(rows: Attention[]): void {
	settingsAttentionRows.set(rows);
	settingsAttention.set(attentionCount(rows));
}

let checkedAt = 0;
let checkedFor = '';

/** Runs every check for the caller and updates the gear's count. A failed or forbidden check counts as nothing, since a dot for a check that cannot run would never clear. */
export async function refreshSettingsAttention(access: MyAccess, force = false): Promise<void> {
	const key = JSON.stringify([access.admin, [...access.root].sort()]);
	if (!force && key === checkedFor && Date.now() - checkedAt < COUNT_TTL_MS) return;
	checkedFor = key;
	checkedAt = Date.now();
	const results = await Promise.allSettled(attentionChecks(access).map((run) => run()));
	publishAttention(results.flatMap((r) => (r.status === 'fulfilled' ? r.value : [])));
}
