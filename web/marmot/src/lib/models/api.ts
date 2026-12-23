import { fetchApi } from '#lib/api.ts';

// The language models an instance connects to, and the defaults chosen for chat and agents. The API never returns a key: has_api_key says whether one is stored.

export type ModelProtocol = 'openai' | 'anthropic';

/** Where a model runs: on hardware you control, at a provider under your own contract, or anywhere else. */
export type ModelLocation = 'local' | 'private' | 'external';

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
	/** As someone declared it. Left out when nobody has, which counts as external. */
	location?: ModelLocation;
	/** What the saved address and model suggest, and why. It decides nothing. */
	location_suggested?: ModelLocation;
	location_reason?: string;
	has_api_key: boolean;
	/** Where a connection from the configuration takes its key from, sent only to people who may manage models. */
	api_key_source?: { type: 'value' | 'file' | 'env'; name?: string };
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
