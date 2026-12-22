import { fetchApi } from '#lib/api.ts';
import type { Asset } from '#lib/assets/types.ts';
import { ApiError, parseApiError, throwApiError } from '#lib/stores/toast.ts';

// Every shape and call of the Agents pages, in one place. The console and the docs say agents; the API keeps its first name, so routes are /api/v1/tasks, /task-runs, /task-proposals, /task-event-sources and /task-alert-sources and its fields say task_id and task_name. Fields the server only returns are optional because Go leaves out empty ones.

export type TriggerType = 'once' | 'schedule' | 'event' | 'manual';

/** Where an event trigger's events come from. */
export type SourceKind = 'catalogue' | 'pipelines' | 'plugin' | 'alert';

/** An alerting system an alert source can be. */
/** The alerting systems an alert source can be; generic is any system that can sign and send a request. */
export type AlertProvider = 'alertmanager' | 'grafana' | 'datadog' | typeof GENERIC_WEBHOOK;

/** The provider of a source anything can send to, listed as an event source of kind alert. */
export const GENERIC_WEBHOOK = 'generic';

/** The one event a generic webhook sends: a signed request arrived. */
export const WEBHOOK_EVENT = 'webhook.received';

/** Alert: an alerting system's label matcher, as Alertmanager writes them. */
export interface AlertLabelMatcher {
	name: string;
	op: '=' | '!=' | '=~' | '!~';
	value: string;
}

/** What narrows an event trigger. A list that is set only matches events carrying one of its values. */
export interface EventFilters {
	namespaces?: string[];
	kinds?: string[];
	name_prefix?: string;
	matchers?: AlertLabelMatcher[];
	severities?: string[];
	asset_types?: string[];
	providers?: string[];
	pipelines?: string[];
	/** Pipelines: succeeded or failed; empty is any. */
	result?: '' | 'succeeded' | 'failed';
}

/** Which events start an agent. */
export interface EventTrigger {
	source_kind: SourceKind;
	/** The plugin a runner serves, or the alerting system. */
	plugin?: string;
	/** Events, or for a plugin its triggers alone or as trigger/condition. */
	events: string[];
	/** Runner sources or alert sources by name; empty is any of the plugin's or system's. */
	sources: string[];
	filter: EventFilters;
}

export type Repeat = 'every_time' | 'after_cooldown';
export type Concurrency = 'coalesce' | 'queue' | 'ignore';

export interface AgentTrigger {
	type: TriggerType;
	/** Once: when to run. Absent means run when the agent is created. */
	run_at?: string;
	/** Schedule: a five field cron expression, read as UTC. */
	cron?: string;
	/** Event: which events start a run. */
	on?: EventTrigger;
	/** Event: whether the same problem reported again starts the agent, and after how long. */
	repeat?: Repeat;
	cooldown_seconds?: number;
	/** Event: what an event does while a run waits or runs, and how many may wait in a queue. */
	concurrency?: Concurrency;
	queue_limit?: number;
}

export interface AgentLimits {
	max_steps?: number;
	max_queries?: number;
	max_rows?: number;
	max_tokens?: number;
	timeout_seconds?: number;
}

export type LimitKey = keyof AgentLimits;

export const LIMIT_KEYS: LimitKey[] = [
	'max_steps',
	'max_queries',
	'max_rows',
	'max_tokens',
	'timeout_seconds'
];

export interface RunAs {
	type: 'user' | 'service_account' | '';
	id: string;
	name: string;
}

/** What the agent made of its instructions. Empty when it handed in nothing (timeouts, model errors, limits, cancellations) and on runs from before outcomes existed. */
export type RunOutcome = 'completed' | 'partial' | 'not_completed' | 'declined' | '';

export type RunStatus = 'pending' | 'running' | 'succeeded' | 'failed' | 'cancelled';
export type RunTrigger = 'once' | 'schedule' | 'event' | 'manual' | 'alert';

export interface RunUsage {
	steps: number;
	queries: number;
	input_tokens: number;
	output_tokens: number;
}

export interface ResultFigure {
	id: string;
	label: string;
	value: unknown;
	display: string;
	query_id: string;
	/** The handle of the query in this run, such as "q1". */
	query: string;
	row: number;
	column: string;
}

export interface ResultTable {
	id: string;
	title: string;
	query_id: string;
	query: string;
	columns: string[];
	rows: unknown[][];
	truncated: boolean;
}

export interface ResultQuery {
	query: string;
	query_id: string;
	source: string;
	statement: string;
}

/** A knowledge entry a run read in full. */
export interface KnowledgeUsed {
	/** The entry's asset id, which /knowledge/[id] takes. */
	id: string;
	mrn: string;
	title: string;
	kind: string;
}

export interface RunResult {
	outcome?: RunOutcome;
	summary: string;
	template: string;
	figures?: ResultFigure[];
	tables?: ResultTable[];
	queries?: ResultQuery[];
	knowledge?: KnowledgeUsed[];
}

export type StepKind = 'message' | 'tool' | 'note';
export type StepStatus = 'ok' | 'error' | 'denied' | 'rejected';

export interface RunStep {
	seq: number;
	kind: StepKind;
	tool?: string;
	input?: Record<string, unknown>;
	summary: string;
	status: StepStatus;
	query_id?: string;
	duration_ms?: number;
	/** What an observation returned, bounded. Untrusted text from the watched system. */
	output?: string;
	created_at: string;
}

export interface AgentRun {
	id: string;
	task_id: string;
	task_name: string;
	status: RunStatus;
	outcome?: RunOutcome;
	trigger: RunTrigger;
	trigger_detail?: Record<string, unknown>;
	requested_by?: string;
	run_as?: RunAs;
	/** The model the provider ran, and the connection it was reached through. */
	model?: string;
	model_connection_id?: string;
	model_connection_name?: string;
	error_code?: string;
	error?: string;
	usage?: RunUsage;
	scheduled_for?: string;
	created_at: string;
	started_at?: string;
	finished_at?: string;
	/** Only present for callers who may read its results. */
	result?: RunResult;
	/** Only present for callers who may read its results. */
	steps?: RunStep[];
	/** Up to 280 characters of plain text from the result, on run lists, for callers who may read its results. */
	excerpt?: string;
	/** The knowledge the result rests on, beside the excerpt on lists. */
	knowledge?: KnowledgeUsed[];
}

/** What an agent can touch beyond the catalog, summarised from its bindings for lists. */
export interface AgentReach {
	/** The agent may propose changes. */
	acts: boolean;
	/** The agent may run reads on served sources. */
	observes?: boolean;
	/** The served sources its bindings name. */
	on?: string[];
}

/** One parameter narrowed: allowed values, or bounds for a whole number. Never wider than the manifest. */
export interface ParamNarrowing {
	values?: string[];
	min?: number;
	max?: number;
}

/** A person or team named to approve a write, in the shape owners take. Name and picture are read only. */
export interface AgentApprover {
	type: 'user' | 'team';
	id: string;
	name?: string;
	username?: string;
	profile_picture?: string;
}

/** A plugin an agent or a ready-made one touches, with the mm-provider-logo key it is shown by. */
export interface AgentSystem {
	plugin: string;
	logo: string;
}

/** One action an agent may use on a served source. */
export interface ActionBinding {
	source: string;
	action: string;
	params?: Record<string, ParamNarrowing>;
	/** Distinct people who must approve a write; 0 runs it without approval where that is allowed, and is lifted to the least anywhere else. Always 0 for a read. */
	approvals: number;
	/** Who approves a write; left empty, the pipeline's owner or an administrator does. */
	approvers?: AgentApprover[];
	/** A run an alert started may act on anything the binding allows, not only the alert's target. */
	any_target: boolean;
	/** The manifest's when the agent was saved; read only. */
	risk?: number;
	reversibility?: Reversibility;
	title?: string;
	manifest_digest?: string;
	/** The plugin behind the source, for its logo, when known; read only. */
	provider?: string;
}

/** Who an agent's results are sent to: one person or one team. Name is read only. */
export interface ReportsTo {
	type: 'user' | 'team';
	id: string;
	name?: string;
}

/** A pipeline's tool or event an agent needs that is switched off. Saving the agent never switches it on. */
export interface SwitchOn {
	/** The pipeline's name, as bindings and event triggers name it. */
	pipeline: string;
	/** The pipeline's id, for a link to where it is switched on. */
	pipeline_id?: string;
	kind: 'tool' | 'trigger';
	name: string;
	title?: string;
}

export interface Agent {
	id: string;
	name: string;
	description?: string;
	prompt: string;
	enabled: boolean;
	disabled_reason?: string;
	trigger: AgentTrigger;
	run_as?: RunAs;
	/** The person who last saved it, who hears about it and may read its results. Empty when a service account saved it or the person's account is gone. */
	owner_user_id?: string;
	/** That person's name, to show people. */
	owner_name?: string;
	/** The model connection it runs on; empty is the default for agents. */
	model_connection_id?: string;
	/** The name of the connection a run would use now; empty when there is none. */
	model?: string;
	/** Who is told when a run finishes; left out, its owner. */
	reports_to?: ReportsTo;
	/** The tools and events it waits for. While any is off the agent is paused. */
	needs_switching_on?: SwitchOn[];
	/** The catalog asset that stands for it. */
	asset_id?: string;
	sources?: string[];
	limits?: AgentLimits;
	next_run_at?: string;
	last_run?: AgentRun;
	/** The most recent run that handed in a result, only for callers who may read its results: with the result from getAgent, with an excerpt in its place on lists. */
	latest_result?: AgentRun;
	created_by?: string;
	created_at: string;
	updated_by?: string;
	updated_at: string;
	/** The reads and writes the agent may use on served sources. */
	actions?: ActionBinding[];
	reach?: AgentReach;
	/** The plugins of the pipelines and query sources it touches, for its logo. */
	systems?: AgentSystem[];
	/** Events a flood held for someone to run or discard. */
	held_events?: number;
	/** Set by a person or by the circuit breaker, whose reason says why. */
	actions_paused?: boolean;
	actions_paused_at?: string;
	actions_paused_by?: string;
	actions_paused_reason?: string;
}

/** The writable fields, as POST and PUT accept them. PUT replaces the whole agent. */
export interface AgentInput {
	name: string;
	description: string;
	prompt: string;
	enabled: boolean;
	trigger: AgentTrigger;
	/** Left out, the agent runs as the caller. */
	run_as_service_account_id?: string;
	sources: string[];
	limits: AgentLimits;
	/** Left out, the agent runs on the default model for agents. */
	model_connection_id?: string;
	/** Left out, its owner is told. */
	reports_to?: Pick<ReportsTo, 'type' | 'id'>;
	/** Replaces the bindings; left out, they are removed. */
	actions: ActionBinding[];
	/** The draft a new agent was made from, for the action log. */
	draft_id?: string;
}

/** What a person asks the model to draft an agent from. */
export interface AgentDraftInput {
	description: string;
	/** What they add when asking for another draft. */
	guidance?: string;
	/** Their IANA time zone, which times in the description are read in. */
	time_zone?: string;
	/** The agent as it stands, for the draft to start from when its words change. */
	current?: AgentDraftCurrent;
}

/** An agent's present name, trigger and tools, for a draft to start from. */
export interface AgentDraftCurrent {
	name: string;
	trigger: AgentTrigger;
	actions: ActionBinding[];
}

/** One binding the model proposed, with its reason. */
export interface AgentDraftAction {
	binding: ActionBinding;
	/** The source's plugin, for its logo. */
	plugin: string;
	reason: string;
	/** A write that sends the result somewhere, such as a report to a channel. */
	delivers_results: boolean;
}

export interface AgentDraftQuestion {
	question: string;
	options: string[];
}

/** A whole agent the model proposed, checked against what the person may grant. Nothing is saved. */
export interface AgentDraftProposal {
	id: string;
	model: string;
	name: string;
	/** The whole agent in one plain sentence. */
	summary: string;
	/** What it does, in a few plain steps. */
	steps: string[];
	prompt: string;
	/** Any schedule in UTC. */
	trigger: AgentTrigger;
	/** When it runs in the person's words and time zone. */
	when?: string;
	reads: AgentDraftAction[];
	writes: AgentDraftAction[];
	assumptions: string[];
	/** Only what blocks the agent, each with answers to pick from when the model could list them. */
	questions: AgentDraftQuestion[];
	/** What the model proposed that the person may not grant here, and why. */
	dropped: string[];
	/** The model connection it proposed; empty is the default for agents. */
	model_connection_id?: string;
	/** Why that model may struggle, such as a context window too small for the agent's tools. */
	model_warning?: string;
	reports_to?: ReportsTo;
	/** What has to be switched on before the agent can run. */
	needs_switching_on: SwitchOn[];
}

export interface AgentCapabilities {
	enabled: boolean;
	/** Why agents cannot run when enabled is false: no_model while no language model is connected, otherwise the configuration switches them off. */
	reason?: 'no_model' | string;
	/** Agents can act here: plugin serving is on and the configuration does not switch actions off. */
	actions?: boolean;
	alert_providers?: AlertProvider[];
	model?: string;
	events?: string[];
	defaults?: AgentLimits;
	ceilings?: AgentLimits;
}

export interface AgentList {
	agents: Agent[];
	total: number;
	/** How many agents matching every filter but state need attention. */
	attention: number;
	/** How many have a run waiting or under way, counted the same way. */
	running: number;
	/** How many are paused, counted the same way. */
	paused: number;
}

/** Active: enabled. Paused: disabled, by a person or by Marmot. Running: a run is waiting or under way. Attention: the last finished run failed, declined, did not complete or only partly did its work, or Marmot paused the agent. */
export type AgentStateFilter = 'active' | 'paused' | 'running' | 'attention';
/** Attention puts what needs a look first, then what is running, then what runs soonest. */
export type AgentSort = 'name' | 'recent' | 'attention';

export interface ListAgentsParams {
	search?: string;
	/** Agents that run as the caller or that the caller last saved. */
	mine?: boolean;
	trigger?: TriggerType;
	/** True for agents that run on their own (a schedule or new data), false for one-off asks. */
	repeating?: boolean;
	state?: AgentStateFilter;
	sort?: AgentSort;
	limit?: number;
	offset?: number;
}

/** Problems: failed or partly done. Changes: proposed a change. */
export type RunKind = 'problems' | 'changes';

export interface AgentRunList {
	runs: AgentRun[];
	total: number;
	/** How many of the agent's runs are of each kind, whatever the kind asked for. */
	counts: Record<RunKind, number>;
}

/** What is happening with the caller's agents now: runs in progress, what runs next and what waits for approval. */
export interface AgentOverview {
	running: {
		id: string;
		task_id: string;
		task_name: string;
		status: RunStatus;
		started_at?: string;
		/** The agent's last step, for callers who may read its results. */
		step?: string;
	}[];
	upcoming: {
		task_id: string;
		task_name: string;
		next_run_at?: string;
		trigger: AgentTrigger;
		/** The run may propose changes. */
		acts?: boolean;
	}[];
	/** Proposals the caller may approve now, oldest first. */
	waiting: WaitingProposal[];
}

// Agents that act (/api/v1/task-actions and /api/v1/task-proposals).

export type Reversibility = 'reversible' | 'self_healing' | 'irreversible' | 'read_only';
export type ParamType = 'string' | 'int' | 'bool' | 'enum' | 'enum_list' | 'string_list';

export interface ActionParam {
	name: string;
	type: ParamType;
	description?: string;
	required?: boolean;
	enum?: string[];
	min?: number;
	max?: number;
	max_items?: number;
	max_length?: number;
	pattern?: string;
}

/** One action in a runner's manifest. */
export interface ActionSpec {
	name: string;
	title?: string;
	description?: string;
	/** 0 reads, 1 bounded, 2 costly, 3 destructive. */
	risk: number;
	reversibility: Reversibility;
	inverse?: string;
	params?: ActionParam[];
	targets?: string[];
	version?: number;
	/** False while the tool is switched off for the pipeline: an agent may name it, and waits until someone switches it on. */
	switched_on?: boolean;
}

export interface TriggerSpec {
	name: string;
	title?: string;
	description?: string;
	/** Every value an event's condition can take, when the trigger sets one. */
	conditions?: string[];
	params?: ActionParam[];
	targets?: string[];
	version?: number;
}

/** What the runner's own policy says about one action. */
export interface PolicyAction {
	name: string;
	approvals?: number;
	/** Who may approve, by Marmot user id or name; empty means anyone Marmot names. */
	approvers?: string[];
	read?: boolean;
}

export interface PolicySummary {
	/** Without it the runner runs no action at all. */
	tools_allowed: boolean;
	tools?: PolicyAction[];
	/** How the runner trusts approvals; empty refuses every write that needs one. */
	approval_trust?: string;
	approval_max_age?: string;
	pinned_manifest?: string;
	triggers?: { name: string; cooldown?: string; params?: Record<string, unknown> }[];
}

export interface ServedActions {
	manifest?: ActionSpec[];
	manifest_digest?: string;
	triggers?: TriggerSpec[];
	triggers_digest?: string;
	policy?: PolicySummary;
}

/** What a pipeline's tools are, as its runner reports them. Informative: the runner enforces its own policy. */
export interface SourceActions {
	source: string;
	connected: boolean;
	report?: ServedActions;
}

export type ProposalStatus =
	| 'pending'
	| 'approving'
	| 'executing'
	| 'succeeded'
	| 'failed'
	| 'stale'
	| 'rejected'
	| 'expired'
	| 'refused'
	| 'undone';

export interface ProposalApproval {
	user_id: string;
	username: string;
	authenticated_at: string;
	approved_at: string;
}

/** One change an agent proposed, as these pages list it. The change's own page shows the rest. */
export interface AgentProposal {
	id: string;
	task_id: string;
	run_id?: string;
	/** The plugin behind the source, for its logo. */
	provider?: string;
	summary: string;
	status: ProposalStatus;
	approvals_required: number;
	/** Who it waits on; empty is the pipeline's owner or an administrator. */
	approvers?: AgentApprover[];
	approvals: ProposalApproval[];
	proposed_at: string;
	expires_at: string;
	approval_expires_at?: string;
	decided_by?: string;
	decided_at?: string;
	executed_at?: string;
	finished_at?: string;
}

/** A proposal as the overview lists it, for the rail. */
export interface WaitingProposal {
	id: string;
	task_id: string;
	task_name: string;
	source: string;
	action: string;
	/** The plugin behind the source, for its logo, when known. */
	provider?: string;
	summary: string;
	target: string;
	risk: number;
	status: ProposalStatus;
	approvals: number;
	approvals_required: number;
	created_at: string;
	expires_at: string;
}

export interface AgentProposalList {
	proposals: AgentProposal[];
	total: number;
	/** How many match the other filters, by status, when asked for. */
	counts?: Partial<Record<ProposalStatus, number>>;
}

/** One event a source sends, with whether a runner's policy allows it. */
export interface EventSpec {
	name: string;
	title?: string;
	description?: string;
	conditions?: { name: string; allowed: boolean }[];
	targets?: string[];
	allowed: boolean;
	/** False while the event is switched off for its pipeline: an agent may name it, and waits until someone switches it on. */
	switched_on?: boolean;
}

/** A runner source or an alert source. */
export interface EventSourceInstance {
	name: string;
	connected: boolean;
	namespaces?: string[];
	/** How an alerting system's alerts arrive: read from a connected source, or sent to an alert source. */
	via?: 'source' | 'webhook';
}

/** One place events come from: the catalog, pipelines, a plugin across its runners, or an alerting system across its alert sources. */
export interface EventSource {
	kind: SourceKind;
	plugin?: string;
	instances: EventSourceInstance[];
	events: EventSpec[];
	pipelines?: string[];
	/** Whether an agent can listen to it now. */
	ready?: boolean;
	/** The plugin whose source, once connected, makes an alerting system ready with nothing else to set up. */
	connect?: string;
}

/** An alerting system set up to send to Marmot. The URL is only given to administrators. */
export interface AlertSource {
	id: string;
	name: string;
	provider: AlertProvider;
	url?: string;
	auth?: string;
	created_by?: string;
	created_at: string;
	rotated_at?: string;
}

/** An alert source with its secret, returned only when it is made or rotated. */
export interface AlertSourceSecret extends AlertSource {
	secret: string;
}

async function ok<T>(res: Response): Promise<T> {
	if (!res.ok) await throwApiError(res);
	return res.json() as Promise<T>;
}

/** One field of an agent the server refused, with what is wrong in words for the person. */
export interface AgentFieldError {
	field: string;
	message: string;
}

/** The server refused an agent's definition, field by field, so the form can show each where it is fixed. */
export class AgentFieldsError extends ApiError {
	fields: AgentFieldError[];

	constructor(info: ConstructorParameters<typeof ApiError>[0], fields: AgentFieldError[]) {
		super(info);
		this.name = 'AgentFieldsError';
		this.fields = fields;
	}
}

// A refused definition comes back with the fields that were wrong; anything else is an error as usual
async function okDefinition<T>(res: Response): Promise<T> {
	if (res.status === 400) {
		let fields: AgentFieldError[] = [];
		try {
			const body = (await res.clone().json()) as { fields?: unknown };
			if (Array.isArray(body.fields))
				fields = body.fields.filter(
					(f): f is AgentFieldError =>
						!!f && typeof f.field === 'string' && typeof f.message === 'string'
				);
		} catch {
			// not JSON: reported as an ordinary error below
		}
		if (fields.length) throw new AgentFieldsError(await parseApiError(res), fields);
	}
	return ok<T>(res);
}

// For routes whose response body the contract does not define: the body is read when there is one and ignored otherwise.
async function okMaybe<T>(res: Response): Promise<T | null> {
	if (!res.ok) await throwApiError(res);
	const text = await res.text();
	if (!text) return null;
	try {
		return JSON.parse(text) as T;
	} catch {
		return null;
	}
}

/** True when the server answered 501: Agents is not enabled on this instance. */
export function isAgentsNotEnabled(err: unknown): boolean {
	return err instanceof ApiError && err.status === 501;
}

/**
 * What this instance offers. A server that answers 501, or that has no such route at all, is
 * reported as not enabled rather than as an error, so pages can say so plainly.
 */
export async function getAgentCapabilities(): Promise<AgentCapabilities> {
	const res = await fetchApi('/tasks/capabilities');
	if (res.status === 501 || res.status === 404) return { enabled: false };
	return ok<AgentCapabilities>(res);
}

export async function listAgents(params: ListAgentsParams = {}): Promise<AgentList> {
	const query = new URLSearchParams();
	if (params.search) query.set('search', params.search);
	if (params.mine) query.set('mine', 'true');
	if (params.trigger) query.set('trigger', params.trigger);
	if (params.state) query.set('state', params.state);
	if (params.repeating !== undefined) query.set('repeating', String(params.repeating));
	if (params.sort) query.set('sort', params.sort);
	if (params.limit !== undefined) query.set('limit', String(params.limit));
	if (params.offset !== undefined) query.set('offset', String(params.offset));
	const suffix = query.toString();
	const body = await ok<Partial<Omit<AgentList, 'agents'>> & { tasks?: Agent[] }>(
		await fetchApi(`/tasks${suffix ? `?${suffix}` : ''}`)
	);
	return {
		agents: body.tasks ?? [],
		total: body.total ?? 0,
		attention: body.attention ?? 0,
		running: body.running ?? 0,
		paused: body.paused ?? 0
	};
}

/** The caller's runs in progress, what runs next and what waits for approval. */
export async function getAgentOverview(): Promise<AgentOverview> {
	const body = await ok<Partial<AgentOverview>>(await fetchApi('/tasks/overview'));
	return {
		running: body.running ?? [],
		upcoming: body.upcoming ?? [],
		waiting: body.waiting ?? []
	};
}

/**
 * The pipelines whose tools an agent can use, with each one's plugin for its logo: those a runner serves, and those whose plugin has tools the instance can run itself, switched on or not. Null when the caller may see neither list.
 */
export async function listServedSources(): Promise<{ name: string; plugin: string }[] | null> {
	const [schedules, tools] = await Promise.all([
		fetchApi('/ingestion/schedules?limit=200'),
		fetchApi('/pipeline-tools')
	]);
	if (!schedules.ok && !tools.ok) return null;
	const out = new Map<string, string>();
	if (schedules.ok) {
		const body = (await schedules.json()) as {
			schedules?: { name: string; plugin_id?: string; served_by_id?: string }[];
		};
		for (const s of body.schedules ?? []) if (s.served_by_id) out.set(s.name, s.plugin_id ?? '');
	}
	if (tools.ok) {
		const body = (await tools.json()) as { pipelines?: { name: string; plugin_id?: string }[] };
		for (const p of body.pipelines ?? []) if (!out.has(p.name)) out.set(p.name, p.plugin_id ?? '');
	}
	return [...out].map(([name, plugin]) => ({ name, plugin }));
}

/** Agents that run elsewhere and report to Marmot, which the catalog holds as assets of type Agent. The asset that stands for one of Marmot's own agents is left out, since the agent itself is listed. */
export async function listObservedAgents(search = ''): Promise<Asset[]> {
	const query = new URLSearchParams({ types: 'Agent', limit: '500' });
	if (search) query.set('q', search);
	const res = await fetchApi(`/assets/search?${query}`);
	// Without access to the catalog there are none to show, which is not an error on this page
	if (res.status === 403) return [];
	const body = await ok<{ assets?: Asset[] }>(res);
	return (body.assets ?? []).filter((a) => !a.metadata?.marmot_agent_id);
}

/** Every place events can come from, in one request: the catalog, pipelines, each plugin a runner serves and each alerting system. */
export async function listEventSources(): Promise<EventSource[]> {
	const body = await ok<{ sources?: EventSource[] }>(await fetchApi('/task-event-sources'));
	return body.sources ?? [];
}

/** Changes only the name: the agent keeps running as it did, unlike a save. */
export async function renameAgent(id: string, name: string): Promise<Agent> {
	return ok(
		await fetchApi(`/tasks/${encodeURIComponent(id)}/rename`, {
			method: 'POST',
			body: JSON.stringify({ name })
		})
	);
}

export async function getAgent(id: string): Promise<Agent> {
	return ok(await fetchApi(`/tasks/${encodeURIComponent(id)}`));
}

export async function createAgent(input: AgentInput): Promise<Agent> {
	return okDefinition(await fetchApi('/tasks', { method: 'POST', body: JSON.stringify(input) }));
}

/** Asks the model to propose a whole agent from a description. Nothing is saved. */
export async function draftAgent(input: AgentDraftInput): Promise<AgentDraftProposal> {
	const body = await ok<Partial<AgentDraftProposal>>(
		await fetchApi('/tasks/draft', { method: 'POST', body: JSON.stringify(input) })
	);
	return {
		id: body.id ?? '',
		model: body.model ?? '',
		name: body.name ?? '',
		summary: body.summary ?? '',
		steps: body.steps ?? [],
		prompt: body.prompt ?? '',
		trigger: body.trigger ?? { type: 'manual' },
		when: body.when ?? '',
		reads: body.reads ?? [],
		writes: body.writes ?? [],
		assumptions: body.assumptions ?? [],
		questions: body.questions ?? [],
		dropped: body.dropped ?? [],
		model_connection_id: body.model_connection_id,
		model_warning: body.model_warning,
		reports_to: body.reports_to,
		needs_switching_on: body.needs_switching_on ?? []
	};
}

/** Replaces the whole agent. The server makes the caller its owner from then on. */
export async function updateAgent(id: string, input: AgentInput): Promise<Agent> {
	return okDefinition(
		await fetchApi(`/tasks/${encodeURIComponent(id)}`, {
			method: 'PUT',
			body: JSON.stringify(input)
		})
	);
}

export async function deleteAgent(id: string): Promise<void> {
	const res = await fetchApi(`/tasks/${encodeURIComponent(id)}`, { method: 'DELETE' });
	if (!res.ok) await throwApiError(res);
}

export async function pauseAgent(id: string): Promise<Agent | null> {
	return okMaybe(await fetchApi(`/tasks/${encodeURIComponent(id)}/pause`, { method: 'POST' }));
}

export async function resumeAgent(id: string): Promise<Agent | null> {
	return okMaybe(await fetchApi(`/tasks/${encodeURIComponent(id)}/resume`, { method: 'POST' }));
}

export async function listAgentRuns(
	agentId: string,
	params: { kind?: RunKind; limit?: number; offset?: number } = {}
): Promise<AgentRunList> {
	const query = new URLSearchParams();
	if (params.kind) query.set('kind', params.kind);
	if (params.limit !== undefined) query.set('limit', String(params.limit));
	if (params.offset !== undefined) query.set('offset', String(params.offset));
	const suffix = query.toString();
	const body = await ok<Partial<AgentRunList>>(
		await fetchApi(`/tasks/${encodeURIComponent(agentId)}/runs${suffix ? `?${suffix}` : ''}`)
	);
	return {
		runs: body.runs ?? [],
		total: body.total ?? 0,
		counts: { problems: body.counts?.problems ?? 0, changes: body.counts?.changes ?? 0 }
	};
}

/** Starts a run now. The run is returned when the server sends it with the 202. */
export async function runAgentNow(agentId: string): Promise<AgentRun | null> {
	return okMaybe(await fetchApi(`/tasks/${encodeURIComponent(agentId)}/runs`, { method: 'POST' }));
}

export async function getAgentRun(runId: string): Promise<AgentRun> {
	return ok(await fetchApi(`/task-runs/${encodeURIComponent(runId)}`));
}

export async function cancelAgentRun(runId: string): Promise<AgentRun | null> {
	return okMaybe(
		await fetchApi(`/task-runs/${encodeURIComponent(runId)}/cancel`, { method: 'POST' })
	);
}

// Agents that act.

const path = encodeURIComponent;

/** What a source's runner last reported. A 404 means no runner has reported anything for it. */
export async function getSourceActions(source: string): Promise<SourceActions | null> {
	const res = await fetchApi(`/task-actions/sources/${path(source)}`);
	if (res.status === 404) return null;
	return ok(res);
}

export async function pauseAgentActions(id: string, reason = ''): Promise<Agent> {
	return ok(
		await fetchApi(`/tasks/${path(id)}/actions/pause`, {
			method: 'POST',
			body: JSON.stringify({ reason })
		})
	);
}

export async function resumeAgentActions(id: string): Promise<Agent> {
	return ok(await fetchApi(`/tasks/${path(id)}/actions/resume`, { method: 'POST' }));
}

/** A request to a generic webhook as a shell script: the body is signed with the secret, and a repeated key is the same event sent twice. */
export function signedRequestExample(url: string): string {
	return `SECRET='the secret above'
body='{"title": "Nightly load failed"}'
signature=$(printf '%s' "$body" | openssl dgst -sha256 -hmac "$SECRET" | sed 's/^.* //')

curl -X POST '${url}' \\
  -H 'Content-Type: application/json' \\
  -H "X-Marmot-Signature: sha256=$signature" \\
  -H 'Idempotency-Key: nightly-load-2026-12-22' \\
  -d "$body"`;
}

/** Sets up an alert source. The secret is in this answer only. */
export async function createAlertSource(
	name: string,
	provider: AlertProvider
): Promise<AlertSourceSecret> {
	return ok(
		await fetchApi('/task-alert-sources', {
			method: 'POST',
			body: JSON.stringify({ name, provider })
		})
	);
}

/** Runs the agent once on every event a flood held. */
export async function runHeldEvents(id: string): Promise<AgentRun | null> {
	return okMaybe(await fetchApi(`/tasks/${path(id)}/held-events/run`, { method: 'POST' }));
}

/** Drops the events a flood held. */
export async function discardHeldEvents(id: string): Promise<Agent> {
	return ok(await fetchApi(`/tasks/${path(id)}/held-events/discard`, { method: 'POST' }));
}

export async function listProposals(
	params: {
		agentId?: string;
		status?: ProposalStatus[];
		waiting?: boolean;
		/** Words to find in the summary or target. */
		search?: string;
		/** Adds how many match the other filters, by status. */
		counts?: boolean;
		limit?: number;
		offset?: number;
	} = {}
): Promise<AgentProposalList> {
	const query = new URLSearchParams();
	if (params.agentId) query.set('task_id', params.agentId);
	if (params.search) query.set('search', params.search);
	if (params.counts) query.set('counts', 'true');
	if (params.status?.length) query.set('status', params.status.join(','));
	if (params.waiting) query.set('waiting', 'true');
	if (params.limit !== undefined) query.set('limit', String(params.limit));
	if (params.offset !== undefined) query.set('offset', String(params.offset));
	const suffix = query.toString();
	const body = await ok<Partial<AgentProposalList>>(
		await fetchApi(`/task-proposals${suffix ? `?${suffix}` : ''}`)
	);
	return { proposals: body.proposals ?? [], total: body.total ?? 0, counts: body.counts };
}
