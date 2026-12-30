<script lang="ts">
	import { afterNavigate } from '$app/navigation';
	import '@marmotdata/elements/chat-panel.js';
	import '@marmotdata/elements/chat-message.js';
	import '@marmotdata/elements/chat-step.js';
	import '@marmotdata/elements/composer.js';
	import '@marmotdata/elements/link.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import type { MmChatPanel } from '@marmotdata/elements/classes/chat-panel.js';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import AssistantItems from './AssistantItems.svelte';
	import ChangeCard from './ChangeCard.svelte';
	import AgentDraftCard from './AgentDraftCard.svelte';
	import ToolChangeCard from './ToolChangeCard.svelte';
	import AssistantUnavailable from './AssistantUnavailable.svelte';
	import EarlierQueries from './EarlierQueries.svelte';
	import QueryCard from './QueryCard.svelte';
	import MakePage from './MakePage.svelte';
	import ToolResultsNotice from './ToolResultsNotice.svelte';
	import { daysFromToday, formatStamp } from '#lib/assistant/stamps.ts';
	import { formatNumber } from '#lib/utils/format.ts';
	import { tick, untrack } from 'svelte';
	import { resolve } from '$app/paths';
	import { auth } from '#lib/stores/auth.ts';
	import { page } from '$app/state';
	import { m } from '#lib/paraglide/messages.js';
	import { ensureRecentSignIn } from '#lib/auth/stepUp.ts';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { pages } from '#lib/pages/state.svelte.ts';
	import { draftState, isAgentDraft, isToolChange } from '#lib/assistant/held.ts';
	import { pageable, splitQueries } from '#lib/assistant/queries.ts';
	import { pageContext } from '#lib/assistant/pageContext.ts';
	import {
		renderReply,
		renderReplyParts,
		withoutLinksTo,
		withoutNavigateLine
	} from '#lib/assistant/render.ts';
	import { buttonProvider, pageIcon, withoutTrailingLabel } from '#lib/assistant/buttons.ts';
	import { beforeUndo } from '#lib/assistant/changeCard.ts';
	import {
		type Action,
		type Conversation,
		type Message,
		type MessageBody,
		type QueryCard as QueryCardBody
	} from '#lib/assistant/api.ts';

	// Marmot's conversation, docked in the shell's assistant column so the page stays usable beside it. Everything is a design-system element: the panel, messages, steps and change requests.
	let { pageTitle = '' }: { pageTitle?: string } = $props();

	let panel = $state<MmChatPanel>();

	// On a phone the panel covers the page, so a link followed from it would seem to do nothing
	afterNavigate(({ type, to }) => {
		const covers =
			panel && panel.getBoundingClientRect().width >= document.documentElement.clientWidth;
		if ((type === 'link' || to?.route.id === '/pages/[id]') && covers) assistant.hide();
	});
	let usePage = $state(true);

	const context = $derived(pageContext(page.route.id, page.params, page.url, pageTitle));
	// The page is offered again whenever the person moves to another
	$effect(() => {
		void page.url.pathname;
		usePage = true;
	});

	// A draft may be saved on the page the person just left, and its card then shows the agent
	$effect(() => {
		void page.url.pathname;
		untrack(() => {
			if (Object.values(assistant.actions).some((a) => isAgentDraft(a) && draftState(a) === 'open'))
				void assistant.reread();
		});
	});

	const errorWords: Record<string, () => string> = {
		busy: m.assistant_error_busy,
		limit_reached: m.assistant_error_limit_reached,
		rate_limited: m.assistant_error_rate_limited,
		reauth_required: m.assistant_error_reauth_required,
		action_closed: m.assistant_error_action_closed,
		not_found: m.assistant_error_not_found,
		link_missing: m.assistant_error_link_missing,
		invalid: m.assistant_error_invalid,
		own_sign_in_required: m.assistant_error_own_sign_in_required,
		model_busy: m.assistant_error_model_busy,
		model_failed: m.assistant_error_model_failed,
		too_long: m.assistant_error_too_long,
		cut_off: m.assistant_error_cut_off,
		refused: m.assistant_error_refused,
		undo_closed: m.assistant_error_undo_closed,
		undo_changed: m.assistant_error_undo_changed,
		undo_failed: m.assistant_error_undo_failed,
		no_model: m.assistant_error_no_model,
		no_default: m.assistant_error_no_default,
		context_too_small: m.assistant_error_context_too_small,
		sensitive_data: m.assistant_error_sensitive_data,
		unavailable: m.assistant_error_failed,
		failed: m.assistant_error_failed
	};
	// How much room a model has and needs is known only to the server, so its words are shown after ours. Why a model gave no answer or was not sent something is also its to say, and trying again may not help, so its words replace ours
	const errorText = (code: string | undefined | null, retryAfter?: number, detail?: string) => {
		if (code === 'model_busy') return busyText(retryAfter);
		if ((code === 'model_failed' || code === 'sensitive_data') && detail) return detail;
		const words = (errorWords[code ?? ''] ?? m.assistant_error_failed)();
		return code === 'context_too_small' && detail ? `${words} ${detail}` : words;
	};
	// A busy model says how long it asked to wait: in minutes, rounded up, or in hours once it is an hour or more
	const busyText = (seconds: number | undefined) => {
		if (!seconds || seconds <= 0) return m.assistant_error_model_busy();
		const minutes = Math.ceil(seconds / 60);
		if (minutes < 60)
			return m.assistant_error_model_busy_minutes({
				count: minutes,
				formatted: String(minutes)
			});
		const hours = Math.round(minutes / 60);
		return m.assistant_error_model_busy_hours({ count: hours, formatted: String(hours) });
	};

	const toolWords: Record<string, () => string> = {
		search: m.assistant_tool_search,
		fetch: m.assistant_tool_fetch,
		get_lineage: m.assistant_tool_get_lineage,
		answer: m.assistant_tool_answer,
		search_knowledge: m.assistant_tool_search_knowledge,
		read_knowledge: m.assistant_tool_read_knowledge,
		list_queryable_sources: m.assistant_tool_list_queryable_sources,
		query_data: m.assistant_tool_query_data,
		search_docs: m.assistant_tool_search_docs,
		read_docs_page: m.assistant_tool_read_docs_page
	};
	// A catalog tool is named in the person's language; an API call by the plain past-tense words the server gives each operation
	const stepLabel = (msg: Message) => toolWords[msg.body.label ?? '']?.() ?? msg.body.label ?? '';

	// Several steps of one kind in a row read as one line, such as "Ran 16 queries, 5 failed", which opens to show each
	const groupWords: Record<string, (p: { count: number }) => string> = {
		query_data: m.assistant_steps_query_data,
		search: m.assistant_steps_search,
		fetch: m.assistant_steps_fetch,
		get_lineage: m.assistant_steps_get_lineage,
		answer: m.assistant_steps_answer,
		search_knowledge: m.assistant_steps_search_knowledge,
		read_knowledge: m.assistant_steps_read_knowledge,
		list_queryable_sources: m.assistant_steps_list_queryable_sources,
		search_docs: m.assistant_steps_search_docs,
		read_docs_page: m.assistant_steps_read_docs_page
	};
	const stepKey = (msg: Message) =>
		msg.body.tool === 'call_api' ? `call_api:${msg.body.label ?? ''}` : (msg.body.tool ?? '');

	type Row =
		| { msg: Message }
		| { key: string; steps: Message[] }
		| { folded: Message[]; mixed: boolean; groups: Row[] }
		| { earlier: Message[] };

	// The button to the form that a pasted connection fills in. Where it goes and what it says come from what was pasted, never from the model, whose own button to that form would be a second way to it.
	const connect = $derived.by<{ after: number; until: number; button: Message } | null>(() => {
		const { pasted } = assistant;
		const question = pasted && assistant.messages.findLast((msg) => msg.body.text === pasted.text);
		if (question?.role !== 'user' || !auth.hasPermission('ingestion', 'manage')) return null;
		const body = {
			path: `${resolve('/pipelines/new')}?plugin=${pasted?.plugin}&schedule=daily`,
			label: m.assistant_pasted_connect({ place: pasted?.place ?? '' })
		};
		const next = assistant.messages.find((msg) => msg.role === 'user' && msg.id > question.id);
		return {
			after: question.id,
			until: next?.id ?? Infinity,
			button: { ...question, id: -question.id, role: 'navigate', body }
		};
	});

	/** Whether a page is the form that the pasted connection fills in. */
	function opensPasted(path: string): boolean {
		const url = new URL(path, window.location.origin);
		if (url.pathname.replace(/\/$/, '') !== resolve('/pipelines/new')) return false;
		const host = url.searchParams.get('set.host') ?? undefined;
		const port = url.searchParams.get('set.port') ?? undefined;
		return assistant.pastedFor(url.searchParams.get('plugin') ?? '', host, port) !== null;
	}

	// What a reply offers sits under it, whatever order the model offered it in: each answer's query cards, then its earlier queries on one line, then its rows, then its navigate buttons, move after its last reply. A last line that only repeats a button's label is dropped, and so is a paragraph that is only a link to a page a row or button already opens. While an answer is still streaming its cards, rows and buttons wait under the stream.
	const arranged = $derived.by<{ messages: Message[]; waiting: Message[] }>(() => {
		const messages: Message[] = [];
		let waiting: Message[] = [];
		let answer: Message[] = [];
		let asked = 0;
		const flush = (done: boolean) => {
			// A step that only found what a change card already names, such as resolving an MRN, says nothing the card does not
			const targets = answer
				.filter((msg) => msg.role === 'action')
				.map((msg) => assistant.actions[msg.body.action_id ?? '']?.path ?? '')
				.filter(Boolean);
			answer = answer.filter(
				(msg) =>
					msg.role !== 'step' ||
					!msg.body.ref ||
					!targets.some((path) => path.includes(encodeURIComponent(msg.body.ref ?? '')))
			);
			const own = connect?.after === asked ? [connect.button] : [];
			const buttons = answer.filter(
				(msg) => msg.role === 'navigate' && !(own.length && opensPasted(msg.body.path ?? ''))
			);
			const items = answer.filter((msg) => msg.role === 'items');
			const { cards, earlier } = splitQueries(answer);
			const rest = answer.filter(
				(msg) => msg.role !== 'navigate' && msg.role !== 'items' && msg.role !== 'query'
			);
			const labels = answer.filter((msg) => msg.role === 'navigate').map((b) => b.body.label ?? '');
			const pages = [
				...buttons.map((b) => b.body.path ?? ''),
				...items.flatMap((msg) => (msg.body.items ?? []).map((item) => item.href))
			];
			const replies = rest.map((msg) =>
				msg.role === 'assistant' && (labels.length || pages.length)
					? {
							...msg,
							body: {
								...msg.body,
								text: withoutLinksTo(withoutTrailingLabel(msg.body.text ?? '', labels), pages)
							}
						}
					: msg
			);
			const after = [...cards, ...earlier, ...items, ...own, ...buttons];
			const at = replies.findLastIndex((msg) => msg.role === 'assistant');
			if (!done) {
				messages.push(...replies);
				waiting = after;
			} else if (at < 0) messages.push(...replies, ...after);
			else messages.push(...replies.slice(0, at + 1), ...after, ...replies.slice(at + 1));
			answer = [];
		};
		for (const msg of assistant.messages) {
			if (msg.role === 'user') {
				flush(true);
				messages.push(msg);
				asked = msg.id;
			} else answer.push(msg);
		}
		flush(!assistant.running);
		return { messages, waiting };
	});

	// A reply still streaming. The server holds back what the kept answer will not have (internal/core/assistant/showable.go)
	const streamed = $derived(renderReply(withoutNavigateLine(assistant.streaming)));

	// Steps of one kind in a row become one line that opens to show each, and so do the queries an answer does not rest on
	function grouped(messages: Message[]): Row[] {
		const out: Row[] = [];
		for (const msg of messages) {
			const last = out.at(-1);
			if (msg.role === 'query' && msg.body.superseded) {
				if (last && 'earlier' in last) last.earlier.push(msg);
				else out.push({ earlier: [msg] });
				continue;
			}
			if (msg.role === 'step' && last) {
				if ('steps' in last && last.key === stepKey(msg)) {
					last.steps.push(msg);
					continue;
				}
				if ('msg' in last && last.msg.role === 'step' && stepKey(last.msg) === stepKey(msg)) {
					out[out.length - 1] = { key: stepKey(msg), steps: [last.msg, msg] };
					continue;
				}
			}
			out.push({ msg });
		}
		return out;
	}

	// Steps show live while an answer runs. Once it is done they fold into one quiet line where the first of them was, such as "Looked things up 6 times, 1 failed", which opens to the steps as they ran
	const rows = $derived.by<Row[]>(() => {
		const out: Row[] = [];
		const all = arranged.messages;
		const lastUser = all.findLastIndex((msg) => msg.role === 'user');
		let start = 0;
		while (start < all.length) {
			if (all[start].role === 'user') {
				out.push({ msg: all[start++] });
				continue;
			}
			let end = start;
			while (end < all.length && all[end].role !== 'user') end++;
			const answer = all.slice(start, end);
			const steps = answer.filter((msg) => msg.role === 'step');
			const live = assistant.running && start > lastUser;
			if (live || steps.length < 2) out.push(...grouped(answer));
			else {
				// Steps all of one kind open to each step; mixed ones to the lines they showed while running
				const mixed = new Set(steps.map(stepKey)).size > 1;
				const groups = mixed ? grouped(steps) : steps.map((msg) => ({ msg }));
				const at = answer.indexOf(steps[0]);
				out.push(...grouped(answer.slice(0, at)));
				out.push({ folded: steps, mixed, groups });
				out.push(...grouped(answer.slice(at).filter((msg) => msg.role !== 'step')));
			}
			start = end;
		}
		return out;
	});

	const offered = $derived(pageable(assistant.messages, assistant.running));
	const offersPage = $derived(Object.keys(offered).length > 0);
	$effect(() => {
		void assistant.conversationId;
		if (offersPage) untrack(() => void pages.load());
	});

	const queryCard = (msg: Message): QueryCardBody => ({
		source: msg.body.source ?? '',
		statement: msg.body.statement ?? '',
		columns: msg.body.columns ?? [],
		rows: msg.body.rows ?? [],
		row_count: msg.body.row_count ?? 0,
		truncated: msg.body.truncated,
		format: msg.body.format,
		unit: msg.body.unit,
		chart: msg.body.chart,
		basis: msg.body.basis,
		superseded: msg.body.superseded
	});

	// What was read along with a message from a chat platform, on one line
	const threadLine = (thread: MessageBody['thread']) =>
		[
			thread?.read &&
				m.assistant_thread_read({ count: thread.read, formatted: formatNumber(thread.read) }),
			thread?.secrets &&
				m.assistant_thread_secrets({
					count: thread.secrets,
					formatted: formatNumber(thread.secrets)
				})
		]
			.filter(Boolean)
			.join('. ');

	// "qwen3:8b · Local Ollama", or the model alone when its connection has no other name
	const modelLine = (model: string | undefined, connection: string | undefined) =>
		model && connection && connection !== model
			? m.assistant_model_line({ model, connection })
			: (model ?? '');

	const outdated = $derived(beforeUndo(assistant.messages, assistant.actions));

	// The model is named once under an answer, on its last message, and again before that only where another model took over
	const captioned = $derived.by(() => {
		const ids: number[] = [];
		let last: Message | null = null;
		for (const msg of assistant.messages) {
			if (msg.role === 'user') last = null;
			if (msg.role !== 'assistant' || !msg.body.model || !msg.body.text?.trim()) continue;
			if (
				last &&
				last.body.model === msg.body.model &&
				last.body.connection === msg.body.connection
			)
				ids.pop();
			ids.push(msg.id);
			last = msg;
		}
		return ids;
	});

	// Allowing what tools return is offered once, where the last answer stopped for it
	const lastHeld = $derived(assistant.messages.findLast((msg) => msg.body.tool_result)?.id);
	const besideHeld = $derived(
		assistant.messages
			.filter((msg, i) => msg.role === 'navigate' && assistant.messages[i - 1]?.body.tool_result)
			.map((msg) => msg.id)
	);
	const lastQuestion = $derived(assistant.messages.findLast((msg) => msg.role === 'user'));
	const stoppedLast = $derived(
		!assistant.running && !!lastHeld && !!lastQuestion && lastQuestion.id < lastHeld
	);

	const rowKey = (row: Row) =>
		'earlier' in row
			? `earlier:${row.earlier[0].id}`
			: 'msg' in row
				? String(row.msg.id)
				: 'folded' in row
					? `folded:${row.folded[0].id}`
					: `steps:${row.steps[0].id}`;

	function groupLine(steps: Message[], mixed = false): string {
		const first = steps[0];
		const count = steps.length;
		const words = groupWords[first.body.label ?? ''];
		const line = mixed
			? m.assistant_steps_all({ count })
			: words
				? words({ count })
				: m.assistant_steps_repeated({ label: stepLabel(first), count });
		const failed = steps.filter((s) => s.body.status === 'error').length;
		return failed ? m.assistant_steps_failed({ line, failed }) : line;
	}

	const groupState = (steps: Message[]) =>
		steps.every((s) => s.body.status === 'error') ? 'failed' : 'done';

	// A new message is always shown, even when the person had scrolled up
	$effect(() => {
		void assistant.messages.length;
		tick().then(() => panel?.scrollToEnd());
	});

	function approve(a: Action) {
		if (!a.destructive) {
			assistant.decide(a.id, true);
			return;
		}
		// Opened from the click, before anything is awaited, so the browser allows the window
		ensureRecentSignIn({ kind: 'approve', name: a.display?.title || a.summary }).then(
			(ok) => {
				if (ok) assistant.decide(a.id, true);
			},
			() => (assistant.error = 'reauth_required')
		);
	}

	// Putting back a change with a removal needs a recent sign-in, as approving one does
	function undo(a: Action) {
		const op = a.undo?.operation ?? '';
		if (!op.startsWith('delete')) {
			assistant.undo(a);
			return;
		}
		ensureRecentSignIn({ kind: 'approve', name: a.display?.title || a.summary }).then(
			(ok) => {
				if (ok) assistant.undo(a);
			},
			() => (assistant.error = 'reauth_required')
		);
	}

	// Past conversations under Today, Yesterday and Earlier, each with a short time: "16:45", "Yesterday 09:12", then "5 Dec"
	const historyGroups = $derived.by(() => {
		const groups: { label: string; list: Conversation[] }[] = [];
		for (const c of assistant.history) {
			const days = daysFromToday(new Date(c.updated_at));
			const label =
				days >= 0
					? m.assistant_history_today()
					: days === -1
						? m.assistant_history_yesterday()
						: m.assistant_history_earlier();
			const last = groups.at(-1);
			if (last?.label === label) last.list.push(c);
			else groups.push({ label, list: [c] });
		}
		return groups;
	});

	async function clearAll() {
		const ok = await MmConfirmDialog.confirm({
			heading: m.assistant_clear_heading(),
			body: m.assistant_clear_body(),
			confirmLabel: m.assistant_clear_confirm()
		});
		if (ok) await assistant.clearAll();
	}

	/** Asks the last question again, for an answer that stopped over what the model may have. */
	function askAgain() {
		const text = lastQuestion?.body.text;
		if (text) ask(text);
	}

	function submit() {
		const text = assistant.draft;
		if (!text.trim() || assistant.running) return;
		assistant.draft = '';
		ask(text);
	}

	function ask(text: string) {
		// Read again when sent, so what the page added about itself since, such as the SQL in its editor, goes too
		assistant.ask(
			text,
			usePage ? pageContext(page.route.id, page.params, page.url, pageTitle) : null
		);
	}
</script>

<!-- A button to a page of Marmot: the logo of the plugin it is about, or an icon for where it goes -->
{#snippet pageButton(path: string, label: string, provider?: string)}
	{@const plugin = buttonProvider(path, provider)}
	{#if plugin}
		<mm-button size="sm" variant="secondary" href={path}>
			<mm-provider-logo slot="icon" provider={plugin} size="16" decorative></mm-provider-logo><span
				class="page-label"
				title={label}
			>
				{label}
			</span>
		</mm-button>
	{:else}
		<mm-button size="sm" variant="secondary" icon={pageIcon(path)} href={path}>
			<span class="page-label" title={label}>{label}</span>
		</mm-button>
	{/if}
{/snippet}

<!-- A failed step opens to why it failed. Steps in a line that the person opened show their reasons at once -->
{#snippet oneStep(step: Message, open = false)}
	{#if step.body.reason}
		<mm-chat-step state="failed" {open}>
			{stepLabel(step)}
			<div slot="detail" class="reason">{step.body.reason}</div>
		</mm-chat-step>
	{:else}
		<mm-chat-step state={step.body.status === 'error' ? 'failed' : 'done'}>
			{stepLabel(step)}
		</mm-chat-step>
	{/if}
{/snippet}

{#snippet stepRow(row: Row)}
	{#if 'steps' in row}
		<mm-chat-step state={groupState(row.steps)}>
			{groupLine(row.steps)}
			<div slot="detail">
				{#each row.steps as step (step.id)}
					{@render oneStep(step, true)}
				{/each}
			</div>
		</mm-chat-step>
	{:else if 'msg' in row}
		{@render oneStep(row.msg, true)}
	{/if}
{/snippet}

<mm-chat-panel
	bind:this={panel}
	heading={assistant.view === 'history'
		? m.assistant_history()
		: assistant.title || m.assistant_open()}
	label={m.assistant_open()}
	onmm-close={() => assistant.hide()}
>
	{#if assistant.view === 'history'}
		<mm-button
			slot="actions"
			size="sm"
			variant="ghost"
			icon="arrow-back"
			label={m.assistant_back()}
			onclick={() => (assistant.view = 'chat')}
		></mm-button>
		<mm-button
			slot="actions"
			size="sm"
			variant="ghost"
			disabled={assistant.history.length === 0 || assistant.running}
			onclick={clearAll}
		>
			{m.assistant_clear_all()}
		</mm-button>
	{:else}
		{#if assistant.ready && assistant.model}
			<mm-text
				slot="actions"
				class="model"
				variant="caption"
				tone="secondary"
				title={modelLine(assistant.model, assistant.connection)}
			>
				{assistant.model}
			</mm-text>
		{/if}
		<mm-button
			slot="actions"
			size="sm"
			variant="ghost"
			icon="history"
			label={m.assistant_history()}
			onclick={() => assistant.loadHistory()}
		></mm-button>
		<mm-button
			slot="actions"
			size="sm"
			variant="ghost"
			icon="add"
			label={m.assistant_new()}
			disabled={assistant.running}
			onclick={() => assistant.reset()}
		></mm-button>
	{/if}

	{#if assistant.view === 'history'}
		{#if assistant.error}
			<mm-callout tone="danger" compact>
				{errorText(assistant.error, undefined, assistant.errorDetail)}
			</mm-callout>
		{/if}
		{#if assistant.history.length === 0}
			<mm-empty-state compact heading={m.assistant_history_empty()}></mm-empty-state>
		{:else}
			{#each historyGroups as group (group.label)}
				<section class="group">
					<h3 class="group-heading">{group.label}</h3>
					<mm-list aria-label={group.label}>
						{#each group.list as c (c.id)}
							<mm-list-item
								interactive
								secondary={formatStamp(c.updated_at)}
								onclick={() => assistant.openPast(c.id)}
							>
								{c.title || m.assistant_untitled()}
								<mm-button
									slot="end"
									size="sm"
									variant="ghost"
									icon="delete"
									label={m.assistant_delete()}
									onclick={(e: MouseEvent) => {
										e.stopPropagation();
										assistant.remove(c.id);
									}}
								></mm-button>
							</mm-list-item>
						{/each}
					</mm-list>
				</section>
			{/each}
		{/if}
	{:else}
		{#if assistant.ready && assistant.messages.length === 0 && !assistant.running}
			<mm-empty-state
				compact
				heading={m.assistant_empty_heading()}
				description={m.assistant_empty_body()}
			></mm-empty-state>
		{/if}
		{#each rows as row (rowKey(row))}
			{#if 'folded' in row}
				<mm-chat-step state={groupState(row.folded)}>
					{groupLine(row.folded, row.mixed)}
					<div slot="detail">
						{#each row.groups as inner (rowKey(inner))}
							{@render stepRow(inner)}
						{/each}
					</div>
				</mm-chat-step>
			{:else if 'steps' in row}
				{@render stepRow(row)}
			{:else if 'earlier' in row}
				<EarlierQueries cards={row.earlier.map(queryCard)} />
			{:else}
				{@const msg = row.msg}
				{#if msg.role === 'user'}
					<mm-chat-message from="person">{msg.body.text}</mm-chat-message>
					{#if msg.body.credential}
						<mm-text variant="caption" tone="warning" block>
							{m.assistant_credential_warning()}
							{#if connect?.after !== msg.id}
								<mm-link href={resolve('/pipelines/new')}>
									{m.assistant_credential_connect()}
								</mm-link>
							{/if}
						</mm-text>
					{/if}
					{#if assistant.masked.includes(msg.body.text ?? '')}
						<mm-text variant="caption" tone="secondary" block>
							{m.assistant_pasted_kept()}
						</mm-text>
					{/if}
					{#if threadLine(msg.body.thread)}
						<mm-text variant="caption" tone="secondary" block>
							{threadLine(msg.body.thread)}
						</mm-text>
					{/if}
				{:else if msg.role === 'assistant' && msg.body.text?.trim()}
					<mm-chat-message from="agent" author={m.assistant_name()}>
						{#each renderReplyParts(msg.body.text ?? '') as part, i (i)}
							{#if 'href' in part && connect && msg.id > connect.after && msg.id < connect.until && opensPasted(part.href)}
								<!-- The button under the answer goes there -->
							{:else if 'href' in part}
								<!-- A paragraph that is only a link to a Marmot page is offered the way navigate offers one -->
								<div class="part">
									{@render pageButton(part.href, part.label)}
								</div>
							{:else}
								<!-- eslint-disable-next-line svelte/no-at-html-tags -- rendered by renderReplyParts: raw HTML escaped, no images, only links that resolve to this origin -->
								<div class="part mm-prose mm-prose-compact">{@html part.html}</div>
							{/if}
						{/each}
						{#if outdated.includes(msg.id)}
							<mm-text class="answered" variant="caption" tone="secondary" block>
								{m.assistant_reply_before_undo()}
							</mm-text>
						{/if}
						{#if captioned.includes(msg.id)}
							<mm-text class="answered" variant="caption" tone="secondary" block>
								{modelLine(msg.body.model, msg.body.connection)}
							</mm-text>
						{/if}
					</mm-chat-message>
				{:else if msg.role === 'notice' && msg.body.text}
					<mm-text variant="caption" tone="secondary" block>{msg.body.text}</mm-text>
				{:else if msg.role === 'step'}
					{@render oneStep(msg)}
				{:else if msg.role === 'action' && msg.body.action_id && assistant.actions[msg.body.action_id]}
					{@const a = assistant.actions[msg.body.action_id]}
					{#if isToolChange(a)}
						<ToolChangeCard action={a} />
					{:else if isAgentDraft(a)}
						<AgentDraftCard action={a} />
					{:else}
						<ChangeCard
							action={a}
							busy={assistant.running}
							undoing={!!assistant.undoing[a.id]}
							undoError={assistant.undoErrors[a.id] ? errorText(assistant.undoErrors[a.id]) : ''}
							onapprove={() => approve(a)}
							ondecline={() => assistant.decide(a.id, false)}
							onundo={() => undo(a)}
						/>
					{/if}
				{:else if msg.role === 'navigate' && besideHeld.includes(msg.id)}
					<!-- What the page is for can be done where the answer stopped -->
				{:else if msg.role === 'navigate' && msg.body.path}
					<div>
						{@render pageButton(msg.body.path, msg.body.label ?? '', msg.body.provider)}
					</div>
				{:else if msg.role === 'query' && msg.body.statement !== undefined}
					<QueryCard card={queryCard(msg)} />
					{#if offered[msg.id] && assistant.conversationId}
						<MakePage
							conversationId={assistant.conversationId}
							questionId={offered[msg.id].question}
							messageId={offered[msg.id].query}
						/>
					{/if}
				{:else if msg.role === 'items' && msg.body.items?.length}
					<AssistantItems items={msg.body.items} />
				{:else if msg.role === 'error' && msg.body.code === 'stopped'}
					<mm-text variant="caption" tone="secondary" block>{m.assistant_stopped()}</mm-text>
				{:else if msg.role === 'error' && msg.body.tool_result}
					{#if msg.id === lastHeld}
						<ToolResultsNotice onagain={stoppedLast ? askAgain : undefined} />
					{:else}
						<ToolResultsNotice brief />
					{/if}
				{:else if msg.role === 'error'}
					<mm-callout tone="warning" compact>
						{errorText(msg.body.code, msg.body.retry_after, msg.body.text)}
					</mm-callout>
				{/if}
			{/if}
		{/each}
		{#if assistant.streaming}
			<mm-chat-message from="agent" author={m.assistant_name()} streaming>
				<!-- eslint-disable-next-line svelte/no-at-html-tags -- rendered by renderReply, as above -->
				<div class="mm-prose mm-prose-compact">{@html streamed}</div>
			</mm-chat-message>
		{:else if assistant.running}
			<mm-chat-step state="running">
				{assistant.starting
					? m.assistant_starting({ name: assistant.starting })
					: m.assistant_thinking()}
			</mm-chat-step>
		{/if}
		{#each grouped(arranged.waiting) as row (rowKey(row))}
			{#if 'earlier' in row}
				<EarlierQueries cards={row.earlier.map(queryCard)} />
			{:else if 'msg' in row}
				{@const msg = row.msg}
				{#if msg.role === 'query'}
					<QueryCard card={queryCard(msg)} />
				{:else if msg.role === 'items' && msg.body.items?.length}
					<AssistantItems items={msg.body.items} />
				{:else if msg.body.path}
					<div>
						{@render pageButton(msg.body.path, msg.body.label ?? '', msg.body.provider)}
					</div>
				{/if}
			{/if}
		{/each}
		{#if assistant.error}
			<mm-callout tone="danger" compact>
				{errorText(assistant.error, undefined, assistant.errorDetail)}
			</mm-callout>
		{/if}
		{#if !assistant.ready}
			<AssistantUnavailable />
		{/if}
		{#if assistant.changed}
			<mm-callout tone="info" compact>
				{m.assistant_changed()}
				<mm-button
					slot="actions"
					size="sm"
					variant="secondary"
					icon="refresh"
					onclick={() => window.location.reload()}
				>
					{m.assistant_reload()}
				</mm-button>
			</mm-callout>
		{/if}

		<!-- Past conversations stay readable without a model, but there is nothing to send to -->
		{#if assistant.ready}
			<div slot="footer" class="foot">
				{#if usePage && context.title}
					<div class="page">
						<!-- design-check-allow button-caption: names the page that goes with the question, which the button leaves out -->
						<mm-text variant="caption" tone="secondary">
							{m.assistant_page_chip({ title: context.title })}
						</mm-text>
						<mm-button
							size="sm"
							variant="ghost"
							icon="close"
							label={m.assistant_page_remove()}
							onclick={() => (usePage = false)}
						></mm-button>
					</div>
				{/if}
				<mm-composer
					label={m.assistant_composer_label()}
					hide-label
					placeholder={m.assistant_composer_placeholder()}
					submit-label={m.assistant_send()}
					rows={2}
					enter-sends
					value={assistant.draft}
					loading={assistant.running}
					disabled={assistant.limitReached}
					onmm-input={(e: CustomEvent<MmValueDetail>) => (assistant.draft = e.detail.value)}
					onmm-submit={submit}
				>
					{#if assistant.running}
						<mm-button slot="footer" size="sm" variant="text" onclick={() => assistant.stop()}>
							{m.assistant_stop()}
						</mm-button>
					{/if}
				</mm-composer>
			</div>
		{/if}
	{/if}
</mm-chat-panel>

<style>
	.reason {
		overflow-wrap: anywhere;
	}
	.model {
		max-inline-size: 9rem;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.answered {
		margin-block-start: var(--space-2);
	}
	.foot {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
	}
	.group {
		display: grid;
		gap: var(--space-1);
	}
	.group-heading {
		margin: var(--space-2) 0 0;
		color: var(--mm-text-2);
		font: var(--text-label);
	}
	/* The app's reset takes the markers off every list */
	.mm-prose :global(ul) {
		list-style: disc;
	}
	.mm-prose :global(ol) {
		list-style: decimal;
	}
	/* A button between paragraphs of a reply keeps the prose's own rhythm, rather than sitting on the line above */
	.part + .part {
		margin-block-start: var(--space-3);
	}
	.page {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2);
		min-inline-size: 0;
	}
	/* A long label is cut on its one line. Clamped rather than kept from wrapping, since the button is as wide as a label that cannot wrap */
	.page-label {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 1;
		line-clamp: 1;
		overflow: hidden;
		white-space: normal;
		overflow-wrap: anywhere;
		line-height: 1.4;
	}
</style>
