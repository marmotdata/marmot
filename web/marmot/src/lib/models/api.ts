import { fetchApi } from '#lib/api.ts';

// The language models an instance connects to, and the defaults chosen for chat and agents. The API never returns a key: has_api_key says whether one is stored.

export type ModelProtocol = 'openai' | 'anthropic';

/** Where a model runs: on hardware you control, at a provider under your own contract, or anywhere else. */
export type ModelLocation = 'local' | 'private' | 'external';

/** Whether a model may be sent personal and confidential data and what cannot be traced, as someone chose for it. */
export type PrivateData = 'allowed' | 'withheld';

export type LocationReason =
	| 'no_base_url'
	| 'unreadable'
	| 'not_your_network'
	| 'hosted_behind_local'
	| 'this_machine'
	| 'private_network'
	| 'local_name'
	| 'no_domain';

/** What a model costs while nobody has entered a price for it, in US dollars per million tokens. */
export interface DefaultPrices {
	input_price_per_mtok: number;
	output_price_per_mtok: number;
	cached_input_price_per_mtok?: number;
	/** How much more a prompt of over above_tokens costs. */
	long_prompt?: { above_tokens: number; input_times: number; output_times: number };
	source: 'list' | 'local';
	/** The day the provider's list was read. */
	read_on?: string;
}

export interface LocationSuggestion {
	location_suggested: ModelLocation;
	location_reason: string;
	location_reason_code: LocationReason;
	/** The provider's list prices, left out when Marmot does not know them. */
	default_prices?: DefaultPrices;
}

export interface ModelConnection {
	id: string;
	name: string;
	protocol: ModelProtocol;
	base_url: string;
	model: string;
	context_tokens: number;
	max_output_tokens: number;
	effort: string;
	input_price_per_mtok?: number;
	output_price_per_mtok?: number;
	/** What input read from the prompt cache costs; without it, the input price. */
	cached_input_price_per_mtok?: number;
	/** What counts while none of the three is entered, left out when Marmot does not know it. */
	default_prices?: DefaultPrices;
	/** As someone declared it. Left out when nobody has, which counts as external. */
	location?: ModelLocation;
	/** Left out when nobody has chosen, and then the location decides. A stricter rule for the whole instance wins. */
	private_data?: PrivateData;
	/** What the saved address and model suggest, and why. It decides nothing. */
	location_suggested?: ModelLocation;
	location_reason?: string;
	location_reason_code?: LocationReason;
	/** The agents that name it. Those that run on the default are not counted. */
	agent_count?: number;
	has_api_key: boolean;
	/** Where a connection from the configuration takes its key from, sent only to people who may manage models. */
	api_key_source?: { type: 'value' | 'file' | 'env'; name?: string };
	/** Set when the connection signs in to Anthropic without a key. The file is sent only to people who may manage models. */
	workload_identity?: {
		federation_rule_id: string;
		organization_id: string;
		service_account_id?: string;
		workspace_id?: string;
		identity_token_path?: string;
	};
	/** The connection comes from the server's configuration and cannot be changed or deleted here. */
	read_only: boolean;
	/** The configuration also uses this connection's name, which then means the configuration's one. */
	name_conflict?: boolean;
	last_test_at?: string;
	last_test_ok?: boolean;
	last_test_message?: string;
	created_at: string;
	updated_at: string;
}

/** What a create or edit sends. On an edit, leaving api_key out keeps the stored key and clear_api_key removes it. */
export interface ModelConnectionInput {
	name: string;
	protocol: ModelProtocol;
	base_url: string;
	model: string;
	context_tokens: number;
	max_output_tokens: number;
	effort: string;
	input_price_per_mtok?: number;
	output_price_per_mtok?: number;
	cached_input_price_per_mtok?: number;
	/** A save replaces the connection, so one that leaves this out takes back what was declared. */
	location?: ModelLocation;
	/** Left out, an edit keeps what was chosen, but for allowed with another address or protocol. */
	private_data?: PrivateData;
	api_key?: string;
	clear_api_key?: boolean;
}

export interface ModelDefaults {
	chat_model_id: string;
	tasks_model_id: string;
	/** Set when the server's configuration fixes the default, so it cannot be changed here. */
	chat_from_config?: boolean;
	tasks_from_config?: boolean;
	/** Set when the chosen model is no longer connected; its id is then empty. */
	chat_removed?: boolean;
	tasks_removed?: boolean;
	/** The models that answer when none is named: the default, or without one the only model connected. */
	chat_in_use_id?: string;
	tasks_in_use_id?: string;
}

export interface ModelTestResult {
	ok: boolean;
	message: string;
	reported_model?: string;
	latency_ms: number;
	server_context_tokens?: number;
	/** The program that said it. */
	service?: string;
	warning?: string;
}

/** A failed request: the server's message, and the field it names when the input was refused. */
export class ModelApiError extends Error {
	constructor(
		message: string,
		readonly field?: string
	) {
		super(message);
	}
}

async function errorOf(res: Response, fallback: string): Promise<ModelApiError> {
	try {
		const data = await res.json();
		const field = Array.isArray(data.fields) && data.fields[0]?.field;
		if (typeof data.error === 'string' && data.error)
			return new ModelApiError(data.error, field || undefined);
	} catch {
		// Not JSON: the fallback says enough
	}
	return new ModelApiError(fallback);
}

async function send<T>(path: string, init: RequestInit, fallback: string): Promise<T> {
	const res = await fetchApi(path, init);
	if (!res.ok) throw await errorOf(res, fallback);
	return (res.status === 204 ? undefined : await res.json()) as T;
}

export interface ModelList {
	models: ModelConnection[];
	/** Set when only the server's configuration may add models, so none can be added, changed or deleted here. */
	managed: boolean;
}

export async function listModels(fallback: string): Promise<ModelList> {
	const data = await send<Partial<ModelList>>('/models', {}, fallback);
	return { models: data.models ?? [], managed: data.managed ?? false };
}

export const createModel = (input: ModelConnectionInput, fallback: string) =>
	send<ModelConnection>('/models', { method: 'POST', body: JSON.stringify(input) }, fallback);

export const updateModel = (id: string, input: ModelConnectionInput, fallback: string) =>
	send<ModelConnection>(
		`/models/${encodeURIComponent(id)}`,
		{ method: 'PUT', body: JSON.stringify(input) },
		fallback
	);

export const deleteModel = (id: string, fallback: string) =>
	send<void>(`/models/${encodeURIComponent(id)}`, { method: 'DELETE' }, fallback);

export const testModel = (id: string, fallback: string) =>
	send<ModelTestResult>(`/models/${encodeURIComponent(id)}/test`, { method: 'POST' }, fallback);

/** Tests settings before they are saved; id lets an edit reuse the stored key. */
export const testModelInput = (input: ModelConnectionInput, id: string, fallback: string) =>
	send<ModelTestResult>(
		'/models/test',
		{ method: 'POST', body: JSON.stringify({ ...input, id: id || undefined }) },
		fallback
	);

export const getModelDefaults = (fallback: string) =>
	send<ModelDefaults>('/models/defaults', {}, fallback);

export const setModelDefaults = (defaults: ModelDefaults, fallback: string) =>
	send<ModelDefaults>(
		'/models/defaults',
		{ method: 'PUT', body: JSON.stringify(defaults) },
		fallback
	);

/** What a service said it has when asked for its models; empty when it does not say. */
export interface OfferedModels {
	models: { id: string; context_tokens?: number }[];
	/** The one to start with, which can use tools, when that can be told. */
	suggested?: string;
	/** Where they were found: the address asked, with the /v1 it lacked. */
	base_url: string;
	/** Why there is no list, when the address or the key is to blame. */
	problem?: 'key_refused' | 'no_answer';
}

/** A model that already answers on the machine Marmot runs on. */
export interface FoundModel {
	service: string;
	base_url: string;
	model: string;
	context_tokens?: number;
	/** The service showed that it runs there. */
	here: boolean;
	/** Its context window has to be raised first. */
	too_small?: boolean;
}

export interface FoundModels {
	models: FoundModel[];
	/** The address to suggest for Ollama on Marmot's own machine. */
	ollama_address: string;
	/** Marmot runs in a container, where localhost is the container itself. */
	in_container?: boolean;
}

export const foundModels = (signal: AbortSignal) =>
	send<FoundModels>('/models/found', { signal }, '');

export const offeredModels = (
	service: { protocol: ModelProtocol; base_url: string; api_key?: string; id?: string },
	signal: AbortSignal
) =>
	send<OfferedModels>(
		'/models/offered',
		{ method: 'POST', body: JSON.stringify(service), signal },
		''
	);

/** Where a model at this address seems to run. Nothing is called or stored. */
export const suggestLocation = (
	address: { base_url: string; model: string },
	signal: AbortSignal,
	fallback: string
) =>
	send<LocationSuggestion>(
		'/models/suggest-location',
		{ method: 'POST', body: JSON.stringify(address), signal },
		fallback
	);

/** The rule for where sensitive data may go. A save takes all of it. */
export interface SensitiveData {
	/** per_model goes by what was chosen for each, and is there until someone chooses another. */
	allowed: 'per_model' | 'local_private' | 'local' | 'any';
	untraced: 'sensitive' | 'allowed';
	/** The model that takes over; empty to stop. */
	continue_on: string;
}

export interface SensitiveDataState extends SensitiveData {
	/** False until someone chooses the rule. */
	chosen: boolean;
	/** Set for a part the server's configuration fixes. */
	allowed_from_config?: boolean;
	untraced_from_config?: boolean;
	continue_on_from_config?: boolean;
	/** Why the model to continue on cannot be used, so Marmot stops instead. */
	continue_on_removed?: boolean;
	continue_on_not_allowed?: boolean;
}

export const getSensitiveData = (fallback: string) =>
	send<SensitiveDataState>('/models/sensitive-data', {}, fallback);

export const setSensitiveData = (rule: SensitiveData, fallback: string) =>
	send<SensitiveDataState>(
		'/models/sensitive-data',
		{ method: 'PUT', body: JSON.stringify(rule) },
		fallback
	);

/** Lets what Marmot can't trace, such as what tools return, go to every model. The rest of the rule is read again and sent back as it is, since the server takes it whole and fills in a default for what is left out. */
export async function allowToolResults(fallback: string): Promise<void> {
	const now = await getSensitiveData(fallback);
	// The server refuses a model to continue on that can't be used, which already stops Marmot instead
	const unusable = now.continue_on_removed || now.continue_on_not_allowed;
	const continue_on = unusable && !now.continue_on_from_config ? '' : now.continue_on;
	await setSensitiveData({ allowed: now.allowed, untraced: 'allowed', continue_on }, fallback);
}

export interface UsageTotal {
	calls: number;
	input_tokens: number;
	output_tokens: number;
	/** The part of the cost that is known; left out when none of it is. */
	cost_usd?: number;
	unpriced_tokens: number;
	cost_status?: 'actual' | 'estimated' | 'unknown';
}

export interface ModelUsage {
	/** In UTC, such as 2026-12. */
	month: string;
	total: UsageTotal;
	/** One without an id is the tests of settings that were not saved yet. */
	connections: (UsageTotal & {
		connection_id: string;
		name: string;
		location?: ModelLocation;
		connected: boolean;
	})[];
	uses: (UsageTotal & { use: string })[];
	agents: (UsageTotal & { task_id: string; name: string })[];
	/** Agents the person may not see, and those deleted since. */
	other_agents?: UsageTotal;
}

export const getModelUsage = (month: string, fallback: string) =>
	send<ModelUsage>(`/models/usage?month=${encodeURIComponent(month)}`, {}, fallback);
