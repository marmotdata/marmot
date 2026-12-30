import { page } from '$app/state';
import type { ConfigObject } from '#components/runs/pipeline.ts';
import { withoutLogins } from '#lib/connect/logins.ts';
import { parse, pastedAfter, withoutPasted, type Pasted } from '#lib/connect/parse.ts';
import { markReauthRequired } from '#lib/auth/stepUpApi.ts';
import {
	AssistantError,
	decide,
	deleteAllConversations,
	deleteConversation,
	getConversation,
	getAvailability,
	isNoModelReason,
	listConversations,
	send,
	undoAction,
	type Action,
	type Availability,
	type Conversation,
	type HeldModel,
	type Message,
	type PageContext,
	type Shown,
	type StreamEvent
} from './api.ts';
import { applyInPlace } from './applied.ts';
import { movedOn, toolChange } from './held.ts';
import { onPage } from './onPage.ts';

const SESSION_KEY = 'marmot:assistant';

/**
 * Marmot's panel, shared by the launcher, the panel and the Ask box on Home. The open conversation survives a reload in this tab, so reloading a page to see a change Marmot made keeps the conversation in view.
 */
class AssistantState {
	/** Null until checked. */
	availability = $state<Availability | null>(null);
	/** The model that answers, by its own name and the name of its connection. */
	model = $state('');
	connection = $state('');
	limitReached = $state(false);
	/** The model may not be sent what tools return, so an answer that needs it stops. */
	toolResultsHeld = $state(false);
	/** What people call the model that answers new messages, or its id where it has no name. */
	modelName = $state('');
	/** Marmot's configuration says which models may, so nobody can allow it here. */
	toolResultsFixed = $state(false);
	/** The ids of all model connections that may not. */
	toolResultsHeldFrom = $state<string[]>([]);
	/** The model agents run on by default, when it is one of them. */
	agentsHeld = $state<HeldModel>();
	/** Where the model runs, when someone has said. */
	location = $state<'local' | 'private' | 'external'>();
	withheld = $state(false);
	open = $state(false);
	view = $state<'chat' | 'history'>('chat');
	conversationId = $state<string | null>(null);
	title = $state('');
	messages = $state<Message[]>([]);
	actions = $state<Record<string, Action>>({});
	/** The reply as it streams in, until it is saved as a message. */
	streaming = $state('');
	/** What a tool waits for to start, until the next event. */
	starting = $state('');
	running = $state(false);
	/** The code of the last refusal or failure, for the panel to word. */
	error = $state<string | null>(null);
	/** What the server said about it, for the refusals whose words only it knows. */
	errorDetail = $state('');
	history = $state<Conversation[]>([]);
	/** The page that was open when a change to something on it ran that the app could not show in place, so that it can be reloaded. Any page opened since has read the change. */
	private outdated = $state('');
	/** What the person was writing, kept across opening and closing. */
	draft = $state('');

	private controller: AbortController | null = null;
	private restoring: Promise<void> | null = null;
	/** Whether the message being sent reached the conversation, so one that did not goes back to the box. */
	private stored = false;

	/** Whether the shell offers Marmot: everyone signed in sees it, and the panel says so when they can't use it, unless this instance does not have it. */
	get offered(): boolean {
		return this.availability !== null && this.availability !== 'off';
	}

	/** Whether the open page still shows something as it was before a change. */
	get changed(): boolean {
		return this.outdated !== '' && this.outdated === page.url.pathname;
	}

	/** Another page is open, which has read what changed before. */
	pageOpened(): void {
		this.outdated = '';
	}

	private ran(action: Action): void {
		if (!applyInPlace(action) && onPage(action, page)) this.outdated = page.url.pathname;
	}

	/** Whether a message can be sent now. */
	get ready(): boolean {
		return this.availability === 'ready';
	}

	/** Checks whether Marmot is there for this person, and the first time puts the panel back as it was before a reload. */
	check(): Promise<void> {
		this.restoring ??= (async () => {
			await this.refresh();
			const saved = readSession();
			if (!this.offered || !saved) return;
			if (saved.conversationId && (this.ready || isNoModelReason(this.availability)))
				await this.load(saved.conversationId).catch(() => this.reset());
			this.open = saved.open;
		})();
		return this.restoring;
	}

	/** Asks again whether Marmot is there, so a model connected since shows without a reload. */
	async refresh(): Promise<void> {
		const { availability, status } = await getAvailability();
		// One failed check says nothing about an assistant that was answering
		if (availability === 'failed' && this.ready) return;
		this.availability = availability;
		this.limitReached = status?.limit_reached ?? false;
		this.toolResultsHeld = status?.tool_results_held ?? false;
		this.modelName = status?.connection || status?.model || '';
		this.toolResultsFixed = status?.tool_results_fixed ?? false;
		this.toolResultsHeldFrom = status?.tool_results_held_from ?? [];
		this.agentsHeld = status?.agents_held;
		this.location = status?.location;
		this.withheld = status?.withheld ?? false;
		if (this.running) return;
		if ((status?.model ?? '') !== this.model) this.connection = '';
		this.model = status?.model ?? '';
	}

	show(): void {
		this.open = true;
		this.view = 'chat';
		this.save();
		void this.refresh();
	}

	hide(): void {
		this.open = false;
		this.save();
	}

	toggle(): void {
		if (this.open) this.hide();
		else this.show();
	}

	/** The last connection pasted, whose settings are kept here and nowhere else until it is connected. */
	pasted = $state.raw<Pasted | null>(null);

	/** Every connection pasted, kept in this tab until the conversation is left, to know its password again. */
	private pastes: Pasted[] = [];

	/** Holds a pasted connection for the form it is needed in. */
	keepPaste(pasted: Pasted): void {
		this.pasted = pasted;
		this.pastes = [...this.pastes, pasted];
	}

	/** The messages that a password was taken out of. */
	masked = $state.raw<string[]>([]);

	/** The settings pasted for a plugin, unless a link to its form names another host or port than they do. */
	pastedFor(plugin: string, host?: string, port?: string): ConfigObject | null {
		const { pasted } = this;
		if (pasted?.plugin !== plugin) return null;
		const named = host?.toLowerCase();
		const there =
			!named ||
			pasted.place
				.toLowerCase()
				.split(', ')
				.some((p) => p === named || p.startsWith(named + ':'));
		const samePort = !port || !pasted.config.port || String(pasted.config.port) === port;
		return there && samePort ? pasted.config : null;
	}

	/** Starts a new conversation; the next message opens it. */
	reset(): void {
		this.pasted = null;
		this.pastes = [];
		this.masked = [];
		this.controller?.abort();
		this.controller = null;
		this.conversationId = null;
		this.title = '';
		this.messages = [];
		this.actions = {};
		this.undoErrors = {};
		this.streaming = '';
		this.running = false;
		this.clearError();
		this.outdated = '';
		this.view = 'chat';
		this.save();
	}

	async load(id: string): Promise<void> {
		// The conversation being answered in is already here
		if (this.running && id === this.conversationId) {
			this.view = 'chat';
			return;
		}
		const detail = await getConversation(id);
		// Opening another one stops the answer in this one
		this.controller?.abort();
		this.controller = null;
		this.running = false;
		if (detail.id !== this.conversationId) {
			this.pasted = null;
			this.pastes = [];
		}
		this.conversationId = detail.id;
		this.title = detail.title;
		this.messages = detail.messages;
		this.actions = Object.fromEntries(detail.actions.map((a) => [a.id, a]));
		this.undoErrors = {};
		this.streaming = '';
		this.clearError();
		this.outdated = '';
		this.view = 'chat';
		this.save();
	}

	/** Opens a past conversation from the list, saying so there when it can't be opened. */
	async openPast(id: string): Promise<void> {
		this.clearError();
		await this.load(id).catch((err) => this.fail(err));
	}

	/** Opens the panel on the conversation a link names, such as one from chat. One that is gone or someone else's gets the same words, and leaves what was open. Returns false when this instance has no Marmot to open it in. */
	async openLinked(id: string): Promise<boolean> {
		await this.check();
		if (!this.offered) return false;
		this.open = true;
		this.view = 'chat';
		if (this.ready || isNoModelReason(this.availability)) {
			try {
				await this.load(id);
			} catch (err) {
				const missing =
					err instanceof AssistantError && (err.code === 'not_found' || err.code === 'invalid');
				this.fail(missing ? new AssistantError('link_missing') : err);
			}
		}
		this.save();
		return true;
	}

	async loadHistory(): Promise<void> {
		this.view = 'history';
		this.clearError();
		try {
			this.history = await listConversations();
		} catch (err) {
			this.fail(err);
		}
	}

	async remove(id: string): Promise<void> {
		this.clearError();
		try {
			await deleteConversation(id);
		} catch (err) {
			this.fail(err);
			return;
		}
		this.history = this.history.filter((c) => c.id !== id);
		if (this.conversationId === id) {
			this.reset();
			this.view = 'history';
		}
	}

	/** Deletes all the person's conversations and shows what is left: one Marmot is answering in stays. */
	async clearAll(): Promise<void> {
		this.clearError();
		let left: Conversation[];
		try {
			await deleteAllConversations();
			left = await listConversations();
		} catch (err) {
			this.fail(err);
			return;
		}
		this.history = left;
		if (this.conversationId && !left.some((c) => c.id === this.conversationId)) {
			this.reset();
			this.view = 'history';
		}
	}

	/** Asks Marmot, opening the panel. A message that is refused before it is stored, such as one that no model can answer, goes back to the box to be edited. */
	async ask(text: string, page: PageContext | null): Promise<void> {
		const message = text.trim();
		if (!message || this.running) return;
		if (!this.ready) {
			this.draft = text;
			this.show();
			return;
		}
		// A password that is pasted with where it goes stays here, for the form it is needed in, also when a later message has it again
		const read = parse(message);
		const pasted = read && pastedAfter(read, this.pastes);
		if (pasted) this.keepPaste(pasted);
		const sent = pasted?.text ?? withoutLogins(withoutPasted(message, this.pastes));
		if (sent !== message) this.masked = [...this.masked, sent];
		this.open = true;
		this.view = 'chat';
		this.stored = false;
		// Shown at once; the saved copy replaces it when the server sends it
		this.messages = [
			...this.messages,
			{
				id: -Date.now(),
				role: 'user',
				body: { text: sent },
				created_at: new Date().toISOString()
			}
		];
		const current = await this.run((onEvent, signal) =>
			send(this.conversationId, sent, page, onEvent, signal)
		);
		if (current && !this.stored && !this.draft.trim()) this.draft = sent;
	}

	async decide(actionId: string, approve: boolean): Promise<void> {
		if (this.running) return;
		await this.run((onEvent, signal) => decide(actionId, approve, onEvent, signal));
	}

	/** Ids of changes whose undo is being sent. */
	undoing = $state<Record<string, boolean>>({});
	/** The code of each change's last refused undo, which its card words. */
	undoErrors = $state<Record<string, string>>({});

	/** Puts back a change Marmot made, and shows the old setting at once where the app keeps it itself. */
	async undo(action: Action): Promise<void> {
		if (this.undoing[action.id] || !action.undo) return;
		this.undoing = { ...this.undoing, [action.id]: true };
		this.undoErrors = without(this.undoErrors, action.id);
		this.clearError();
		try {
			const undone = await undoAction(action.id);
			this.actions = { ...this.actions, [undone.id]: undone };
			const back = { ...undone, operation: action.undo.operation, body: action.undo.body };
			this.ran(back);
		} catch (err) {
			if (err instanceof AssistantError && err.code.startsWith('undo_'))
				this.undoErrors = { ...this.undoErrors, [action.id]: err.code };
			else this.fail(err);
		} finally {
			this.undoing = without(this.undoing, action.id);
		}
	}

	/**
	 * Decides something kept outside the conversation, such as a change through a plugin's tool or an agent's draft, and resolves with how it stands as soon as the server says so, while Marmot's answer still streams. A refusal rejects, for the card to say where the person pressed. An answer that never came rejects with the code lost, since what was sent may still be done.
	 */
	decideHeld(actionId: string, approve: boolean, shown?: Shown): Promise<Action> {
		if (this.running) return Promise.reject(new AssistantError('busy'));
		return new Promise((resolve, reject) => {
			let settled = false;
			const refuse = (err: unknown): boolean => {
				if (settled) return false;
				settled = true;
				reject(err);
				return true;
			};
			void this.run(
				(onEvent, signal) =>
					decide(
						actionId,
						approve,
						(e) => {
							onEvent(e);
							if (settled || e.event !== 'action' || e.data.id !== actionId) return;
							if (e.data.status === 'running') return;
							settled = true;
							resolve(e.data);
						},
						signal,
						shown
					),
				(err) => refuse(err instanceof AssistantError ? err : new AssistantError('lost'))
			).then(() => {
				refuse(new AssistantError('lost'));
				// An undo that ran changes the card of what it undid as well, which only reading the conversation shows
				const action = this.actions[actionId];
				if (action && toolChange(action)?.undo_of) void this.reread();
			});
		});
	}

	/** Asks to put back a change through a plugin's tool. That may wait for approval too, as a card of its own, so the conversation is read again. */
	async undoHeld(actionId: string): Promise<Action> {
		const now = await undoAction(actionId);
		this.actions = { ...this.actions, [now.id]: now };
		await this.reread();
		return now;
	}

	/** Reads the open conversation again, for cards whose state is kept elsewhere. Leaves it as it is while Marmot answers or when it cannot be read. */
	async reread(): Promise<void> {
		const id = this.conversationId;
		if (!id || this.running) return;
		const detail = await getConversation(id).catch(() => null);
		if (!detail || this.running || this.conversationId !== id) return;
		this.messages = detail.messages;
		this.actions = Object.fromEntries(detail.actions.map((a) => [a.id, a]));
	}

	stop(): void {
		this.controller?.abort();
	}

	/** Runs one turn, and returns whether it is still the one on show: starting or opening another conversation leaves it behind. */
	private async run(
		start: (onEvent: (e: StreamEvent) => void, signal: AbortSignal) => Promise<void>,
		/** Takes a failure that is said elsewhere, and returns whether it did. */
		refused?: (err: unknown) => boolean
	): Promise<boolean> {
		const controller = new AbortController();
		const current = () => this.controller === controller;
		this.controller = controller;
		this.running = true;
		this.clearError();
		this.streaming = '';
		try {
			await start((e) => {
				if (current()) this.apply(e);
			}, controller.signal);
		} catch (err) {
			if (current() && !refused?.(err)) {
				if (err instanceof DOMException && err.name === 'AbortError') this.keepStopped();
				else this.fail(err);
			}
		}
		if (!current()) return false;
		// A refused message never reached the conversation
		this.messages = this.messages.filter((m) => m.id >= 0);
		this.running = false;
		this.streaming = '';
		this.starting = '';
		this.controller = null;
		this.save();
		return true;
	}

	/** Keeps what was written of a stopped answer. The server keeps the same, but the stream that would bring it is closed; ids between two of the server's hold its place until the conversation is next loaded. */
	private keepStopped(): void {
		const last = this.messages.at(-1);
		if (!last || last.id < 0) return;
		const created_at = new Date().toISOString();
		const kept: Message[] = [
			{ id: last.id + 0.5, role: 'error', body: { code: 'stopped' }, created_at }
		];
		if (this.streaming.trim())
			kept.unshift({
				id: last.id + 0.25,
				role: 'assistant',
				body: { text: this.streaming, model: this.model, connection: this.connection },
				created_at
			});
		this.messages = [...this.messages, ...kept];
	}

	private clearError(): void {
		this.error = null;
		this.errorDetail = '';
	}

	/** Shows what went wrong. The server refusing for want of a recent sign-in is the last word on it, so the next approval confirms first rather than being refused again. */
	fail(err: unknown): void {
		const code = err instanceof AssistantError ? err.code : 'failed';
		// The panel says no model answers in place of the box, so an error would say it twice
		if (isNoModelReason(code)) {
			this.availability = code;
			return;
		}
		this.error = code;
		this.errorDetail = err instanceof AssistantError ? err.detail : '';
		if (code === 'reauth_required') markReauthRequired();
	}

	private apply(e: StreamEvent): void {
		this.starting = e.event === 'starting' ? e.data.name : '';
		switch (e.event) {
			case 'conversation':
				this.conversationId = e.data.id;
				this.title = e.data.title;
				this.save();
				break;
			case 'message': {
				const m = e.data;
				// The person's own message replaces the copy shown while sending
				const list =
					m.role === 'user' ? this.messages.filter((x) => x.id >= 0) : this.messages.slice();
				if (m.role === 'user') {
					this.stored = true;
					this.actions = movedOn(this.actions);
				}
				if (!list.some((x) => x.id === m.id)) list.push(m);
				this.messages = list;
				if (m.role === 'assistant') this.streaming = '';
				break;
			}
			case 'text':
				this.streaming += e.data.text;
				break;
			// Words such as "Now I'll query the costs" go once the lookup they came with is made
			case 'retract':
				this.streaming = '';
				break;
			case 'action':
				this.actions = { ...this.actions, [e.data.id]: e.data };
				// A change the app can show at once, such as the theme, needs no reload, and nor does one with a card that says what became of it
				if (e.data.status === 'done' && !e.data.ref) this.ran(e.data);
				break;
			case 'error':
				this.fail(new AssistantError(e.data.code, e.data.error));
				break;
			case 'turn':
				if (e.data.model) {
					this.model = e.data.model;
					this.connection = e.data.connection ?? '';
				}
				break;
			case 'done':
				break;
		}
	}

	private save(): void {
		try {
			sessionStorage.setItem(
				SESSION_KEY,
				JSON.stringify({ open: this.open, conversationId: this.conversationId })
			);
		} catch {
			// Private windows may refuse storage; the panel works without it
		}
	}
}

function without<T>(record: Record<string, T>, key: string): Record<string, T> {
	const rest = { ...record };
	delete rest[key];
	return rest;
}

function readSession(): { open: boolean; conversationId: string | null } | null {
	try {
		const raw = sessionStorage.getItem(SESSION_KEY);
		return raw ? JSON.parse(raw) : null;
	} catch {
		return null;
	}
}

export const assistant = new AssistantState();
