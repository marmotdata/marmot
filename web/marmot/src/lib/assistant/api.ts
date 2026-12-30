import { fetchApi } from '#lib/api.ts';
import { timeZone } from '#lib/utils/timeZone.ts';

/** What the browser tells Marmot about the open page: a hint for the model, never a fact it acts on. */
export interface PageContext {
	path: string;
	title?: string;
	kind?: string;
	id?: string;
	detail?: string;
}

/** A model that may not be sent what tools return, and where it runs, as someone declared it. */
export interface HeldModel {
	name: string;
	location?: 'local' | 'private' | 'external';
	/** Someone chose that it is not sent private data. */
	withheld?: boolean;
}

export interface AssistantStatus {
	/** False when the assistant is there but can't answer yet; reason says why. */
	available?: boolean;
	/** no_model until someone connects a language model, no_default when several are connected and none is chosen for chat. */
	reason?: string;
	/** The model that answers new messages. */
	model?: string;
	/** What people call its connection. */
	connection?: string;
	/** The model may not be sent what tools return, so an answer that needs it stops. */
	tool_results_held?: boolean;
	/** Marmot's configuration says so, and nobody can allow it here. */
	tool_results_fixed?: boolean;
	/** The ids of all model connections that may not be sent it. */
	tool_results_held_from?: string[];
	/** The model agents run on by default, when it is one of them. */
	agents_held?: HeldModel;
	/** Where the model runs, as someone declared it. */
	location?: 'local' | 'private' | 'external';
	/** Someone chose that it is not sent private data. */
	withheld?: boolean;
	limit_reached?: boolean;
	turns_per_day?: number;
	tokens_per_month?: number;
	turns_today?: number;
	tokens_this_month?: number;
}

export interface Conversation {
	id: string;
	title: string;
	created_at: string;
	updated_at: string;
}

export type MessageRole =
	| 'user'
	| 'assistant'
	| 'step'
	| 'action'
	| 'navigate'
	| 'items'
	| 'query'
	/** A plain line between messages, such as that the conversation continues on another model. */
	| 'notice'
	| 'error';

/** A query Marmot ran: its first rows, how many there were and its SQL. */
export interface QueryCard {
	source: string;
	statement: string;
	columns: string[];
	rows: string[][];
	row_count: number;
	truncated?: boolean;
	/** How the model asked for a single value to be shown; absent when it gave none the server knows. */
	format?: 'currency' | 'percent' | 'count' | 'number' | 'duration' | 'date';
	/** A currency code such as USD, or a measure such as ms, for format. */
	unit?: string;
	/** How the card draws every row the query returned; absent when the rows suit no chart. */
	chart?: Chart;
	/** An earlier query of the turn that the answer does not rest on: shown folded, without its chart. */
	superseded?: boolean;
	/** The result was shown to the person and not sent to the model, which may not have it. */
	withheld?: boolean;
	/** What the query covers, in the server's words, such as which rows it leaves out; absent when that is not certain. */
	basis?: string;
}

/** A chart the server chose for a query's rows (internal/core/assistant/chart.go), laid out by chart.ts. */
export interface Chart {
	kind: 'line' | 'bar' | 'stacked' | 'multiples' | 'heatmap';
	x: string;
	y: string;
	series?: string;
	/** x, then series for multiples and heatmap, then y, as the source gave them; a date or time in ISO 8601 */
	rows: string[][];
	/** The smallest bars of a long ranking, folded into one */
	other?: { count: number; value: string };
	/** The period left off the end of a line because it is not over yet */
	partial?: string;
	/** The query may have left out rows, as LIMIT 10 does, so the values drawn add up to no total of all */
	cut?: boolean;
}

/** What Marmot shows as a row: built on the server from what the person may read. */
export interface AssistantItem {
	/** One of itemKinds in internal/core/assistant/items.go, to which a build may add. */
	kind: string;
	name: string;
	/** An asset's type, which also says which kind of knowledge an entry is. */
	type?: string;
	detail?: string;
	provider?: string;
	/** A status pill state, only when it needs attention. */
	state?: string;
	at?: string;
	href: string;
}

/** How Marmot works for everyone on the instance. */
export interface AssistantSettings {
	retention_days: number;
}

export interface MessageBody {
	text?: string;
	/** On a reply: the model that wrote it. */
	model?: string;
	/** On a reply: the name of the connection that model was reached through. */
	connection?: string;
	page?: { path: string; title?: string };
	/** On a message written in a chat thread: how many of the thread's messages were read with it, and how many were left out because they may hold a secret. */
	thread?: { read: number; secrets?: number };
	/** On a person's message: it looks like it holds a password, key or token. */
	credential?: boolean;
	tool?: string;
	label?: string;
	status?: string;
	/** On a failed step: why, in the source's own words on one line. */
	reason?: string;
	action_id?: string;
	/** On a step that found something: its id, so a step that only found the target of a change shown as a card can be left out. */
	ref?: string;
	/** On a step that answered from the catalog: the ids of the assets it named, what matters most first. */
	named?: string[];
	path?: string;
	/** On a button to a page about a plugin: the plugin, for its logo. */
	provider?: string;
	code?: string;
	/** On a model_busy error: how long the model asked to wait, in seconds, when it said. */
	retry_after?: number;
	/** What a pipeline's tool returned is what the model was not sent. */
	tool_result?: boolean;
	items?: AssistantItem[];
	source?: string;
	statement?: string;
	columns?: string[];
	rows?: string[][];
	row_count?: number;
	truncated?: boolean;
	format?: QueryCard['format'];
	unit?: string;
	chart?: Chart;
	superseded?: boolean;
	basis?: string;
}

export interface Message {
	id: number;
	role: MessageRole;
	body: MessageBody;
	created_at: string;
}

export type ActionStatus =
	| 'pending'
	| 'running'
	| 'done'
	| 'failed'
	| 'rejected'
	| 'expired'
	| 'dismissed'
	/** Waits for someone other than the person looking. Only on a change that stays, as is stale. */
	| 'waiting'
	/** What it would change moved on before it ran. */
	| 'stale';

/** One line of a change's card: a field and its value before and after. Field is empty for a line that is only a consequence, such as "3 lose this term". */
export interface FieldChange {
	field?: string;
	before?: string;
	after: string;
}

/** What a change's card says, built on the server from the request and what the person may read, never from the model's words. */
export interface ChangeDisplay {
	title: string;
	/** The title once the change has run, such as "Switched to dark mode". */
	done_title?: string;
	/** The word on the approve button, such as "Pause". */
	verb: string;
	changes?: FieldChange[];
	/** The changes are everything the request writes, in full. */
	whole?: boolean;
}

/** The request that puts a change back. */
export interface UndoRequest {
	operation: string;
	path_params?: Record<string, string>;
	query?: Record<string, unknown>;
	body?: unknown;
}

/** A change Marmot asked to make. summary is the API's own description; reason is the model's words, kept but not shown. */
export interface Action {
	id: string;
	conversation_id: string;
	operation: string;
	method: string;
	path: string;
	body?: unknown;
	summary: string;
	reason: string;
	destructive: boolean;
	status: ActionStatus;
	response_status?: number;
	/** On a failed change: it may have been made all the same, as Marmot stopped while it ran. */
	outcome_unknown?: boolean;
	created_at: string;
	expires_at: string;
	decided_at?: string;
	/** Absent on changes asked for before cards had their own words. */
	display?: ChangeDisplay;
	/** Set when one request can put the change back. */
	undo?: UndoRequest;
	undone_at?: string;
	/** It may have been undone since, as Marmot stopped while undoing it. */
	undo_unknown?: boolean;
	/** What it is known by outside Marmot's own API, when it came from a tool beside it. */
	ref?: string;
	/** Kept outside the conversation, so a new message leaves it waiting. */
	stays?: boolean;
	/** What its card shows beyond display, read by held.ts. */
	details?: unknown;
}

export interface ConversationDetail extends Conversation {
	messages: Message[];
	actions: Action[];
}

/** A refusal from the assistant's API, by its code. */
export class AssistantError extends Error {
	readonly code: string;
	/** The server's own words, when it gave any. */
	readonly detail: string;

	constructor(code: string, detail = '') {
		super(detail || code);
		this.code = code;
		this.detail = detail;
	}
}

async function failure(response: Response): Promise<AssistantError> {
	const data = (await response.json().catch(() => null)) as {
		code?: string;
		error?: string;
	} | null;
	if (data?.code) return new AssistantError(data.code, data.error ?? '');
	// A proxy that gave up waiting answers without Marmot's own code, while Marmot carries on
	if (response.status === 502 || response.status === 504) return new AssistantError('lost');
	return new AssistantError(response.status === 404 ? 'not_found' : 'failed', data?.error ?? '');
}

/** Whether Marmot can be asked: ready, waiting for a model to be connected or for one to be chosen, not for this person, not on this instance (off), or not answering just now (failed). */
export type Availability = 'ready' | NoModelReason | 'no_access' | 'off' | 'failed';

/** Why no model answers, which an administrator settles in Settings → Models. */
export type NoModelReason = 'no_model' | 'no_default';

export const isNoModelReason = (code: string | null | undefined): code is NoModelReason =>
	code === 'no_model' || code === 'no_default';

/** Whether Marmot is there for this person, and its status when it answered. Never throws, so a page that offers Marmot works the same without it. */
export async function getAvailability(): Promise<{
	availability: Availability;
	status?: AssistantStatus;
}> {
	try {
		const response = await fetchApi('/assistant/status');
		if (response.status === 404) return { availability: 'off' };
		if (response.status === 403) return { availability: 'no_access' };
		if (!response.ok) return { availability: 'failed' };
		const status: AssistantStatus | null = await response.json();
		if (!status) return { availability: 'failed' };
		if (status.available !== false) return { availability: 'ready', status };
		return { availability: isNoModelReason(status.reason) ? status.reason : 'failed', status };
	} catch {
		return { availability: 'failed' };
	}
}

export async function listConversations(limit = 30): Promise<Conversation[]> {
	const response = await fetchApi(`/assistant/conversations?limit=${limit}`);
	if (!response.ok) throw await failure(response);
	return (await response.json()).conversations ?? [];
}

export async function getConversation(id: string): Promise<ConversationDetail> {
	const response = await fetchApi(`/assistant/conversations/${encodeURIComponent(id)}`);
	if (!response.ok) throw await failure(response);
	return response.json();
}

export async function deleteConversation(id: string): Promise<void> {
	const response = await fetchApi(`/assistant/conversations/${encodeURIComponent(id)}`, {
		method: 'DELETE'
	});
	if (!response.ok) throw await failure(response);
}

/** Deletes all the person's conversations, except one Marmot is answering in. */
export async function deleteAllConversations(): Promise<number> {
	const response = await fetchApi('/assistant/conversations', { method: 'DELETE' });
	if (!response.ok) throw await failure(response);
	return (await response.json()).deleted ?? 0;
}

export async function getSettings(): Promise<AssistantSettings> {
	const response = await fetchApi('/assistant/settings');
	if (!response.ok) throw await failure(response);
	return response.json();
}

export async function saveSettings(settings: AssistantSettings): Promise<AssistantSettings> {
	const response = await fetchApi('/assistant/settings', {
		method: 'PUT',
		body: JSON.stringify(settings)
	});
	if (!response.ok) throw await failure(response);
	return response.json();
}

export type StreamEvent =
	| { event: 'conversation'; data: Conversation }
	/** Sent before the first word of a reply, with the model that writes it. */
	| { event: 'turn'; data: { id: string; model?: string; connection?: string; location?: string } }
	| { event: 'message'; data: Message }
	| { event: 'text'; data: { text: string } }
	/** The text streamed so far was written beside a lookup, before its result, and is not part of the reply. */
	| { event: 'retract'; data: Record<string, never> }
	| { event: 'action'; data: Action }
	/** What a tool works on is starting, and the call waits for it. */
	| { event: 'starting'; data: { name: string } }
	| { event: 'done'; data: { status: string } }
	| { event: 'error'; data: { code: string; error: string } };

/** Reads server-sent events from a response body, calling onEvent for each. */
export async function readEvents(
	body: ReadableStream<Uint8Array>,
	onEvent: (e: StreamEvent) => void
): Promise<void> {
	const reader = body.getReader();
	const decoder = new TextDecoder();
	let buffer = '';
	for (;;) {
		const { value, done } = await reader.read();
		if (done) break;
		buffer += decoder.decode(value, { stream: true });
		let end: number;
		while ((end = buffer.indexOf('\n\n')) >= 0) {
			const block = buffer.slice(0, end);
			buffer = buffer.slice(end + 2);
			let name = '';
			let data = '';
			for (const line of block.split('\n')) {
				if (line.startsWith('event: ')) name = line.slice(7);
				else if (line.startsWith('data: ')) data += line.slice(6);
			}
			if (!name || !data) continue;
			try {
				onEvent({ event: name, data: JSON.parse(data) } as StreamEvent);
			} catch {
				// A malformed event is skipped; the turn's own record is reloaded at the end
			}
		}
	}
}

async function stream(
	endpoint: string,
	body: unknown,
	onEvent: (e: StreamEvent) => void,
	signal?: AbortSignal
): Promise<void> {
	const response = await fetchApi(endpoint, {
		method: 'POST',
		body: body === undefined ? undefined : JSON.stringify(body),
		headers: { Accept: 'text/event-stream' },
		signal
	});
	if (!response.ok || !response.body) throw await failure(response);
	await readEvents(response.body, onEvent);
}

/** Sends a message, starting a conversation when conversationId is empty, and streams Marmot's turn. */
export function send(
	conversationId: string | null,
	text: string,
	page: PageContext | null,
	onEvent: (e: StreamEvent) => void,
	signal?: AbortSignal
): Promise<void> {
	return stream(
		'/assistant/messages',
		{
			conversation_id: conversationId ?? undefined,
			text,
			page: page ?? undefined,
			time_zone: timeZone() || undefined
		},
		onEvent,
		signal
	);
}

/** Puts back a change that ran, and returns it marked as undone. */
export async function undoAction(actionId: string): Promise<Action> {
	const response = await fetchApi(`/assistant/actions/${encodeURIComponent(actionId)}/undo`, {
		method: 'POST'
	});
	if (!response.ok) throw await failure(response);
	return response.json();
}

/** What the card showed the person who approves, for a change or a draft that can move on while it waits. */
export interface Shown {
	version: string;
	/** The target's name as they typed it, where the change asks for that. */
	typed?: string;
	/** Why they approve it, where the change asks for that. */
	reason?: string;
	/** Approve changes like it in advance too, where the card offered that. */
	dont_ask_again?: boolean;
}

/** Approves or declines a change and streams the rest of the turn. */
export function decide(
	actionId: string,
	approve: boolean,
	onEvent: (e: StreamEvent) => void,
	signal?: AbortSignal,
	shown?: Shown
): Promise<void> {
	return stream(
		`/assistant/actions/${encodeURIComponent(actionId)}/${approve ? 'approve' : 'reject'}`,
		approve ? shown : undefined,
		onEvent,
		signal
	);
}
