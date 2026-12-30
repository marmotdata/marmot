import { fetchApi } from '#lib/api.ts';
import { m } from '#lib/paraglide/messages.js';
import { selectionOf, withReads } from './pipelineTools.ts';

// The changes people and agents ask for through a plugin's tools, and what each pipeline has switched on. The server says what the person looking may do, in `can`, so nothing here works that out.

export type ChangeStatus =
	| 'pending'
	| 'approving'
	| 'executing'
	| 'succeeded'
	| 'failed'
	| 'stale'
	| 'refused'
	| 'rejected'
	| 'expired'
	| 'undone';

/** One thing the person looking could do. When they cannot, code is what the server would answer and reason says why in words to show. */
export interface Option {
	allowed: boolean;
	code?: string;
	reason?: string;
	needs?: ('recent_sign_in' | 'confirm_name' | 'reason')[];
}

export interface Plan {
	target: string;
	target_kind: string;
	summary: string;
	diff?: string;
	before?: unknown;
	after?: unknown;
	warnings?: string[];
}

export interface Result {
	target: string;
	target_kind: string;
	summary: string;
	before?: unknown;
	after?: unknown;
	warnings?: string[];
}

export interface Account {
	id: string;
	username: string;
}

export interface ApproverRecord {
	when_planned: Account[];
	now: Account[];
	joined: Account[];
	left: Account[];
	deactivated: Account[];
}

export interface Change {
	id: string;
	origin: string;
	/** The agent that asked for it, and its run. */
	task_id?: string;
	task_name?: string;
	run_id?: string;
	pipeline_id?: string;
	source: string;
	action: string;
	/** What the plugin called the tool when it was asked for. Missing on older changes. */
	tool_title?: string;
	params?: Record<string, unknown>;
	risk: number;
	reversibility: string;
	run_as: { type: string; id: string; name: string };
	reason: { text: string; written_by: 'model' | 'marmot' };
	target: string;
	target_kind: string;
	summary: string;
	plan?: Plan;
	result?: Result;
	status: ChangeStatus;
	approvals_required: number;
	approval_rule: 'none' | 'approvers' | 'two_people' | 'sole_admin' | 'earlier' | 'standing';
	approval_reason?: string;
	/** Set when that is only what the agent read before it asked. An approval in advance then covers this exact change alone. */
	approval_reason_read?: boolean;
	approvers: { type: 'user' | 'team'; id: string; name?: string }[];
	approvals: {
		user_id: string;
		username: string;
		name: string;
		approved_at: string;
		/** Why they approved it, where the change asked for that. */
		reason?: string;
	}[];
	/** The people whose approval it waits for now, by name. */
	waits_for?: string[];
	approver_record?: ApproverRecord;
	/** Names the plan on screen. Approving sends it back, so nobody approves a plan they have not read. */
	version: string;
	proposed_at: string;
	expires_at: string;
	approval_expires_at?: string;
	decided_by?: string;
	/** What they are called now. */
	decided_by_name?: string;
	decided_at?: string;
	executed_at?: string;
	finished_at?: string;
	error?: string;
	error_code?: string;
	outcome_unknown: boolean;
	/** An undo of it may have run and nobody can say. */
	undo_unknown?: boolean;
	/** Whoever asked for it took it back, rather than someone else declining it. */
	cancelled?: boolean;
	undo_of?: string;
	/** Who asked for this undo, which run_as does not say. The name is missing once they are deleted. */
	undo_asked_by?: string;
	undo_asked_by_id?: string;
	undone_by?: string;
	undo_waiting?: string;
	confirm_name?: string;
	can: {
		approve: Option;
		reject: Option;
		replan: Option;
		undo: Option;
		follow_up?: Option;
		/** Missing on a change a conversation kept from before there was one. */
		dont_ask_again?: Option;
		/** What the person would agree to with it. */
		dont_ask_again_says?: string;
	};
	/** What to know before deciding. Missing in a list. */
	card?: Card;
	/** How it reaches its target: direct, change_source for a change to the repository that defines something else, or break_glass for one that goes round what manages its target. */
	path?: string;
	/** open once a break_glass change ran, until somebody says the same change was made where its target is defined. */
	follow_up?: 'open' | 'done';
	path_evidence?: { says: string; manager?: string; about: string; ref?: string }[];
	plan_receipt?: unknown;
	execute_receipt?: unknown;
}

/** The words are the server's, the same in chat and here. */
export interface Card {
	how: string;
	/** Missing when Marmot cannot tell which asset the change is about, or the person may not view assets. */
	dependents?: { count: number; assets: { mrn: string; name: string }[]; unsure?: number };
	owners: string[];
	undo: string;
}

/** What somebody said about changes that are still to come: an approval given in advance, or something that is never done. */
export interface StandingRule {
	id: string;
	mode: 'allow' | 'deny';
	says: string;
	set_by: { id: string; name?: string };
	pipeline: string;
	/** Empty in a deny for every tool, and target in one for everything. */
	tool: string;
	target: string;
	/** What the change is given, for an approval of one exact change. Only for whoever gave it and those who see every change. */
	params?: Record<string, unknown>;
	expires_at?: string;
}

/** What an approval says besides yes. */
export interface Approval {
	/** The target's name as the person typed it, where the change asks for that. */
	typed?: string;
	/** Why they approve it, where the change asks for that. */
	reason?: string;
	/** Approve changes like it in advance too, where the card offered that. */
	dont_ask_again?: boolean;
}

export interface ChangeList {
	actions: Change[];
	total: number;
	limit: number;
	offset: number;
}

export interface ChangeEvent {
	seq: number;
	kind: string;
	/** user:<username> for a person, marmot for what nobody asked for. */
	actor: string;
	detail?: Record<string, unknown>;
	created_at: string;
}

export interface ToolParam {
	name: string;
	description: string;
	type: 'string' | 'int' | 'bool' | 'enum' | 'enum_list' | 'string_list';
	required?: boolean;
	/** Left out when it is 0. */
	min?: number;
	max?: number;
	max_length?: number;
	enum?: string[];
	max_items?: number;
}

/** A tool as an asset's page lists it, with the pipeline that offers it. */
export interface AssetTool {
	pipeline: string;
	name: string;
	title: string;
	description: string;
	read_only: boolean;
	risk: number;
	reversibility: string;
	approvals: number;
	connected: boolean;
}

export interface AssetTools {
	tools: AssetTool[];
	managed_by: { says: string; manager?: string }[];
}

export interface PipelineTool {
	name: string;
	title: string;
	description: string;
	targets: string[];
	read_only: boolean;
	risk: number;
	reversibility: string;
	always_asks: boolean;
	/** The tool that undoes this one, by name. Undoing needs that one on too. */
	inverse?: string;
	params: ToolParam[];
	on: boolean;
	serving: boolean;
	approvals?: number;
	/** The label of the list in the pipeline's settings that needs an entry before this reads anything. */
	empty_list?: string;
	/** The label of the setting that has to be on before this reads anything. */
	off_setting?: string;
	/** Why this one cannot be switched on for the pipeline while others can. */
	problem?: string;
}

/** A repository a GitHub connection covers. Tools read a private one only once it is chosen. */
export interface ToolRepository {
	id: number;
	name: string;
	private: boolean;
	chosen: boolean;
}

export interface ToolRepositories {
	repositories: ToolRepository[];
	/** Why tools can read nothing through the connection, when they cannot. */
	can_read: Option;
	/** What keeps tools that are on from reading some of it, and the page where it is put right. */
	problems?: { code: string; reason: string; path?: string; label?: string }[];
}

export interface TriggerSettings {
	params?: Record<string, unknown>;
	cooldown?: string;
}

export interface PipelineTrigger {
	name: string;
	title: string;
	description: string;
	targets: string[];
	params: ToolParam[];
	conditions?: string[];
	on: boolean;
	settings?: TriggerSettings;
	/** Why it cannot be switched on, or why it is on and does not manage to watch. */
	problem?: string;
}

export interface PipelineTools {
	pipeline_id: string;
	pipeline: string;
	plugin_id: string;
	/** own when someone's own runner serves the pipeline, whose policy file says what is on. */
	runner: 'local' | 'own';
	connected: boolean;
	tools: PipelineTool[];
	triggers: PipelineTrigger[];
	can_switch_on: Option;
	can_switch_off: Option;
	/** The settings, as dotted paths, that take the pipeline's secret again when they change, since a tool that is on and changes things goes by them. */
	secret_lists?: string[];
	/** The settings, as dotted paths, that whoever asks may change without entering the pipeline's secret again. */
	free_lists?: string[];
	/** Whether it signs in through a GitHub connection, whose private repositories are chosen for tools one by one. */
	connection?: boolean;
	updated_by?: string;
	updated_at?: string;
}

export interface ChangeSettings {
	paused: boolean;
	reason: string;
	updated_by: string;
	/** What they are called now. */
	updated_by_name?: string;
	updated_at: string;
	available: boolean;
}

export interface LocalRunnerState {
	status:
		| 'disabled'
		| 'idle'
		| 'waiting_for_lock'
		| 'leading'
		| 'needs_encryption_key'
		| 'policy_invalid'
		| 'pooler';
	healthy: boolean;
	message?: string;
	since: string;
	restarts: number;
	problems: { pipeline: string; message: string }[];
	audit_faults: { file: string; message: string; found: string }[];
}

/** A refused or failed request. code is what to act on; a 403 without one is a missing permission. A lost connection has code lost and status 0: what was sent may still have been done. */
export class ChangeError extends Error {
	readonly status: number;
	readonly code: string;

	constructor(message: string, status: number, code = '') {
		super(message);
		this.status = status;
		this.code = code;
		this.name = 'ChangeError';
	}
}

async function send<T>(path: string, init: RequestInit = {}): Promise<T> {
	let res: Response;
	try {
		res = await fetchApi(path, init);
	} catch (e) {
		if (e instanceof TypeError) throw new ChangeError(m.changes_error_lost(), 0, 'lost');
		throw e;
	}
	if (res.ok) return (res.status === 204 ? undefined : await res.json()) as T;
	const body = (await res.json().catch(() => null)) as { error?: string; code?: string } | null;
	// A proxy that gave up waiting answers without Marmot's own code
	const gaveUp = !body?.code && (res.status === 502 || res.status === 504);
	throw new ChangeError(
		gaveUp ? m.changes_error_lost() : body?.error || m.changes_error_failed(),
		res.status,
		gaveUp ? 'lost' : body?.code
	);
}

const post = (body?: unknown): RequestInit => ({
	method: 'POST',
	body: body === undefined ? undefined : JSON.stringify(body)
});
const at = (id: string) => `/actions/${encodeURIComponent(id)}`;

export function listChanges(
	filter: {
		status?: string;
		pipeline?: string;
		search?: string;
		waiting?: boolean;
		follow_up?: boolean;
		limit?: number;
		offset?: number;
	} = {}
): Promise<ChangeList> {
	const q = new URLSearchParams();
	for (const [key, value] of Object.entries(filter)) if (value) q.set(key, String(value));
	return send(`/actions?${q}`);
}

export const getChange = (id: string) => send<Change>(at(id));

export const getChangeEvents = (id: string) =>
	send<{ events: ChangeEvent[] }>(`${at(id)}/events`).then((r) => r.events ?? []);

/** Approves the plan that has this version. The last approval runs the change and the answer waits for it, up to two minutes, so read its status: an answer does not mean the change worked. */
export const approveChange = (id: string, version: string, said: Approval = {}) =>
	send<Change>(`${at(id)}/approve`, post({ version, ...said }));

/** Says that the same change was made where the target is defined, or need not be. */
export const closeFollowUp = (id: string) => send<Change>(`${at(id)}/followed-up`, post());

export const declineChange = (id: string, reason = '') =>
	send<Change>(`${at(id)}/reject`, post(reason ? { reason } : undefined));

export const replanChange = (id: string) => send<Change>(`${at(id)}/replan`, post());

/** Asks for the change that undoes this one, which waits for approval like any other. */
export const undoChange = (id: string) => send<Change>(`${at(id)}/undo`, post());

export const listStandingRules = () =>
	send<{ rules: StandingRule[] }>('/action-rules').then((r) => r.rules ?? []);

/** Ends a rule at once, so that a person is asked again. */
export const withdrawRule = (id: string) =>
	send<void>(`/action-rules/${encodeURIComponent(id)}`, { method: 'DELETE' });

export const getChangeSettings = () => send<ChangeSettings>('/actions/settings');

export const setChangesPaused = (paused: boolean, reason: string) =>
	send<ChangeSettings>('/actions/settings', {
		method: 'PUT',
		body: JSON.stringify({ paused, reason: reason || undefined })
	});

export const getLocalRunner = () => send<LocalRunnerState>('/local-runner');

export const listPipelineTools = () =>
	send<{ pipelines: PipelineTools[]; total: number }>('/pipeline-tools?limit=100');

export const getPipelineTools = (id: string) =>
	send<PipelineTools>(`/pipeline-tools/${encodeURIComponent(id)}`);

/** Sets everything that is on for a pipeline: what is left out is switched off. */
export const setPipelineTools = (
	id: string,
	tools: string[],
	triggers: Record<string, TriggerSettings>,
	readsOnly = false,
	privateRepositories?: number[]
) =>
	send<PipelineTools>(`/pipeline-tools/${encodeURIComponent(id)}`, {
		method: 'PUT',
		body: JSON.stringify({
			tools,
			triggers,
			reads_only: readsOnly || undefined,
			private_repositories: privateRepositories
		})
	});

/** The repositories a pipeline's GitHub connection covers. */
export const getToolRepositories = (id: string) =>
	send<ToolRepositories>(`/pipeline-tools/${encodeURIComponent(id)}/repositories`);

/** The same for a connection whose pipeline nobody has saved yet. */
export const getConnectionRepositories = (connection: string) =>
	send<ToolRepositories>('/pipeline-tools/repositories', {
		method: 'POST',
		body: JSON.stringify({ connection })
	});

/** Whether a pipeline nobody has saved yet could have tools, and why not. Config says of each secret only that it is filled in. */
export const checkPipelineTools = (
	pluginId: string,
	config: Record<string, unknown>,
	signal: AbortSignal
) =>
	send<Option>('/pipeline-tools/check', {
		method: 'POST',
		body: JSON.stringify({ plugin_id: pluginId, config }),
		signal
	});

/** Switches on every tool that only reads for a pipeline, with the private repositories they may read, and leaves the rest as it is. */
export async function letRead(id: string, privateRepositories?: number[]): Promise<void> {
	const now = await getPipelineTools(id);
	const next = withReads(selectionOf(now), now.tools, true);
	await setPipelineTools(id, next.tools, next.triggers, true, privateRepositories);
}

/** The tools that work on an asset, and what the catalog says manages it. */
export const getAssetTools = (assetId: string) =>
	send<AssetTools>(`/assets/tools/${encodeURIComponent(assetId)}`);
