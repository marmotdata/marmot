<script lang="ts">
	import '@marmotdata/elements/change-request.js';
	import '@marmotdata/elements/code-sample.js';
	import { onMount, tick, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import type { ChangeRequestState } from '@marmotdata/elements/classes/change-request.js';
	import { m } from '#lib/paraglide/messages.js';
	import { auth } from '#lib/stores/auth.ts';
	import { changeKicker } from '#lib/assistant/changeCard.ts';
	import type { ActionStatus } from '#lib/assistant/api.ts';
	import { confirmIdentity } from '#lib/auth/stepUp.ts';
	import { markReauthRequired, StepUpError } from '#lib/auth/stepUpApi.ts';
	import {
		approveChange,
		ChangeError,
		declineChange,
		getChange,
		getChangeEvents,
		replanChange,
		undoChange,
		type Account,
		type Change,
		type ChangeEvent
	} from '#lib/changes/api.ts';
	import {
		actorName,
		approverNames,
		askedBy,
		askerName,
		changeTitle,
		couldApprove,
		exactJson,
		hasLongSummary,
		isOpen,
		isStarting,
		mayApprove,
		needs,
		type Phase,
		phaseOf,
		pillOf,
		riskLine,
		shownValues,
		toolName,
		undoneKicker,
		until,
		visible,
		warningsHeading
	} from '#lib/changes/view.ts';
	import { refreshWaitingChanges } from '#lib/changes/waiting.ts';
	import { formatStamp } from '#components/runs/pipeline.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';
	import ChangeHistory from './ChangeHistory.svelte';
	import ChangeValues from './ChangeValues.svelte';
	import LongText from './LongText.svelte';

	/** The change's card in Ask Marmot: the same decisions, sent through the conversation so Marmot hears of them, and without what the change's own page has room for. */
	interface InChat {
		/** The change as the conversation has it; left out when it is gone or not this person's to see. */
		change?: Change;
		/** What it was called, for when it cannot be shown. */
		title: string;
		/** Marmot is answering, so nothing can be decided. */
		busy: boolean;
		approve: (version: string, typed: string) => Promise<Change>;
		decline: () => Promise<Change>;
		undo: () => Promise<Change>;
	}

	// One change someone or something asked for through a plugin's tool: what it does, who it waits for and what became of it. The buttons follow what the API says this person may do, and an approval names the plan that was on screen.
	let { id, ontitle, chat }: { id: string; ontitle?: (title: string) => void; chat?: InChat } =
		$props();

	const POLL_SOON_MS = 3000;
	const POLL_MS = 15_000;

	type Doing = '' | 'approve' | 'decline' | 'replan' | 'undo';
	interface Note {
		tone: 'info' | 'warning' | 'danger';
		heading?: string;
		text: string;
	}

	let change = $state<Change | null>(untrack(() => chat?.change ?? null));
	let events = $state<ChangeEvent[]>([]);
	let loadError = $state<{ kind: 'missing' | 'access' | 'failed'; text: string } | null>(null);
	let doing = $state<Doing>('');
	let note = $state<Note | null>(null);
	/** A plan made since the one on screen. It is offered rather than swapped in, so nobody approves words that changed under them. */
	let newer = $state<Change | null>(null);
	/** The connection went while a decision was being sent, so the page keeps looking for what became of it. */
	let lost = $state(false);
	let signInAgain = $state(false);
	let typed = $state('');
	let typedError = $state('');
	let declineOpen = $state(false);
	let declineReason = $state('');
	let now = $state(Date.now());
	let said = $state('');
	let nameField = $state<HTMLElement | null>(null);
	let card = $state<HTMLElement | null>(null);

	let phase = $derived<Phase | null>(change ? phaseOf(change, now) : null);
	let mine = $derived(!!change && askedBy(change, auth.getCurrentUserId()));
	let mayApproveNow = $derived(!!change?.can.approve.allowed && phase === 'yours' && !newer);
	let mayDecline = $derived(
		!!change?.can.reject.allowed && !!change && isOpen(change) && phase !== 'expired'
	);
	let heading = $derived(change ? changeTitle(change) : '');
	let shownPlan = $derived(change && phase ? shownValues(change, phase) : undefined);
	let warnings = $derived([
		...new Set([...(change?.plan?.warnings ?? []), ...(change?.result?.warnings ?? [])])
	]);
	let left = $derived(change ? change.approvals_required - change.approvals.length : 0);
	let iApproved = $derived(!!change?.approvals.some((a) => a.user_id === auth.getCurrentUserId()));

	// The element has its own words for these; the rest get theirs from the pill, with its outcome hidden
	const NATIVE: Partial<Record<Phase, ChangeRequestState>> = {
		yours: 'pending',
		others: 'pending',
		held: 'pending',
		running: 'running',
		done: 'done',
		failed: 'failed',
		declined: 'declined',
		expired: 'expired'
	};
	const KICKER: Record<Phase, ActionStatus> = {
		yours: 'pending',
		others: 'pending',
		held: 'pending',
		running: 'running',
		done: 'done',
		undone: 'done',
		failed: 'failed',
		unknown: 'failed',
		refused: 'failed',
		stale: 'rejected',
		declined: 'rejected',
		cancelled: 'rejected',
		expired: 'expired'
	};

	// A look that started before a decision came back is older than it, so its answer is dropped
	let turn = 0;

	function take(next: Change, decided = false) {
		if (decided) turn++;
		if (
			!decided &&
			!doing &&
			change &&
			isOpen(change) &&
			isOpen(next) &&
			next.version !== change.version
		) {
			newer = next;
			note = null;
			return;
		}
		const before = phase;
		change = next;
		newer = null;
		if (lost && next.status !== 'executing') {
			lost = false;
			note = null;
		}
		ontitle?.(heading);
		const after = phaseOf(next);
		if (before && before !== after) said = pillOf(after, next).label;
	}

	async function look(decided = false) {
		const mineTurn = turn;
		try {
			const [next, log] = await Promise.all([getChange(id), getChangeEvents(id).catch(() => null)]);
			if (mineTurn !== turn) return;
			if (log) events = log;
			take(next, decided);
			loadError = null;
		} catch (e) {
			// A page that already shows the change keeps showing it when one look fails
			if (change || mineTurn !== turn) return;
			const err = e instanceof ChangeError ? e : null;
			loadError =
				err?.status === 404
					? { kind: 'missing', text: '' }
					: err?.status === 403
						? { kind: 'access', text: '' }
						: { kind: 'failed', text: err?.message ?? m.changes_error_failed() };
		}
	}

	// What the conversation says of the change since, such as after it was read again
	let given = untrack(() => chat?.change);
	$effect(() => {
		const next = chat?.change;
		untrack(() => {
			if (!next || next === given) return;
			given = next;
			take(next);
			void readLog();
		});
	});

	async function readLog() {
		try {
			events = await getChangeEvents(id);
		} catch {
			// The next look reads it again
		}
	}

	function showNewer() {
		if (!newer) return;
		change = newer;
		newer = null;
		note = null;
		typed = '';
		typedError = '';
		void readLog();
		void focusCard();
	}

	async function focusCard() {
		await tick();
		// The element keeps focus by itself when only its state changed
		if (!card?.contains(document.activeElement)) card?.focus({ preventScroll: true });
	}

	async function failed(e: unknown) {
		if (e instanceof StepUpError) {
			note = { tone: 'danger', text: e.message };
			return;
		}
		const err = e instanceof ChangeError ? e : null;
		const text = err?.message ?? m.changes_error_failed();
		switch (err?.code) {
			case 'plan_changed':
				typed = '';
				await look(true);
				note = {
					tone: 'warning',
					heading: m.changes_plan_changed(),
					text: m.changes_plan_changed_body()
				};
				await focusCard();
				return;
			case 'reauth_required':
				markReauthRequired();
				signInAgain = true;
				note = {
					tone: 'warning',
					heading: m.changes_sign_in_again(),
					text: m.changes_sign_in_again_body()
				};
				return;
			case 'confirm_name':
				typedError = m.changes_name_wrong();
				nameField?.focus();
				return;
			case 'lost':
				lost = true;
				note = { tone: 'warning', heading: m.changes_lost(), text: m.changes_lost_body() };
				await look();
				return;
		}
		await look(true);
		// Someone else may have decided it first or a tool may be off, and then what the page shows now says it
		if (err?.code === 'closed' && change && !isOpen(change))
			note = { tone: 'info', text: m.changes_already_closed() };
		else if (phase === 'held' && change?.can.approve.code === err?.code) note = null;
		else note = { tone: 'danger', text };
	}

	/** Runs one decision at a time. A second click while one is under way does nothing. */
	async function act(what: Doing, signIn: boolean, run: (shown: Change) => Promise<Change>) {
		if (doing || !change || chat?.busy) return;
		const shown = change;
		doing = what;
		note = null;
		try {
			// Straight from the click, before anything else is awaited, so the browser lets the window open
			if (signIn && !(await confirmIdentity({ kind: 'approve', name: heading }))) return;
			signInAgain = false;
			const next = await run(shown);
			if (next.id !== id) {
				void refreshWaitingChanges(true);
				await goto(resolve('/actions/[id]', { id: next.id }));
				return;
			}
			typed = '';
			take(next, true);
			await readLog();
			void focusCard();
		} catch (e) {
			await failed(e);
		} finally {
			doing = '';
			void refreshWaitingChanges(true);
		}
	}

	function approve() {
		if (!change || !mayApproveNow) return;
		typedError = '';
		if (needs(change.can.approve, 'confirm_name') && !typed) {
			typedError = m.changes_name_missing();
			nameField?.focus();
			return;
		}
		void act('approve', signInAgain || needs(change.can.approve, 'recent_sign_in'), (shown) =>
			chat ? chat.approve(shown.version, typed) : approveChange(shown.id, shown.version, typed)
		);
	}

	function decline() {
		declineOpen = false;
		void act('decline', false, (shown) =>
			chat ? chat.decline() : declineChange(shown.id, declineReason.trim())
		);
	}

	const replan = () => act('replan', false, (shown) => replanChange(shown.id));
	const undo = () =>
		act('undo', signInAgain || !!change?.can.undo.needs?.includes('recent_sign_in'), (shown) =>
			chat ? chat.undo() : undoChange(shown.id)
		);

	const names = (accounts: Account[]) => accounts.map((a) => visible(a.username)).join(', ');

	let waitsFor = $derived.by(() => {
		if (!change) return '';
		const named = approverNames(change);
		if (named.length) return named.map(visible).join(', ');
		const may = mayApprove(events).filter((u) => !change?.approvals.some((a) => a.username === u));
		return may.length
			? m.changes_waits_for_named({ names: may.map(visible).join(', ') })
			: m.changes_waits_for_default();
	});

	let mayReplan = $derived(
		!!change?.can.replan.allowed && (phase === 'stale' || change.can.approve.code === 'plan_again')
	);
	let why = $derived(
		phase === 'held' || phase === 'others' ? (change?.can.approve.reason ?? '') : ''
	);

	/** The row of who it waits for could mean them too, so only the server's reason says why they cannot approve it. Anyone else reads in that row that it is not for them. */
	let whyNotMe = $derived(
		change?.can.approve.code !== 'not_allowed' ||
			(change.approvers.length
				? change.approvers.some((a) => a.type === 'team' || a.id === auth.getCurrentUserId())
				: couldApprove(events, auth.getCurrentUserId()))
	);

	onMount(() => {
		if (!change) void look();
		else if (isOpen(change) || change.status === 'rejected') void readLog();
		let timer: ReturnType<typeof setTimeout>;
		let looked = Date.now();
		// Beats at the quick pace throughout, so an approval sent between two slow looks shows that it runs within seconds
		const beat = () => {
			now = Date.now();
			const soon =
				lost ||
				doing === 'approve' ||
				phase === 'running' ||
				(phase === 'held' && !!change && isStarting(change));
			const open = soon || !change || isOpen(change);
			// While a decision other than an approval is sent, its own answer is the news
			const due = open && !document.hidden && (!doing || doing === 'approve');
			if (due && (soon || now - looked >= POLL_MS)) {
				looked = now;
				void look().finally(next);
			} else next();
		};
		let gone = false;
		const next = () => {
			if (!gone) timer = setTimeout(beat, POLL_SOON_MS);
		};
		next();
		return () => {
			// An answer still on its way is for a page that is gone
			turn++;
			gone = true;
			clearTimeout(timer);
		};
	});
</script>

{#snippet modelReason(c: Change)}
	{#if c.reason.text && c.reason.written_by === 'model'}
		<div class="said model">
			<span class="label">{m.changes_reason_model({ name: visible(c.run_as.name) })}</span>
			<LongText text={c.reason.text} />
		</div>
	{/if}
{/snippet}

{#snippet other(changeId: string, words: string)}
	<mm-link href={resolve('/actions/[id]', { id: changeId })}>{words}</mm-link>
{/snippet}

{#if loadError?.kind === 'missing'}
	{#if chat}
		<mm-callout tone="info" compact heading={visible(chat.title)}>{m.changes_missing()}</mm-callout>
	{:else}
		<mm-empty-state level={1} heading={m.changes_missing()} description={m.changes_missing_body()}>
			<mm-button slot="action" variant="secondary" href={resolve('/actions')}>
				{m.changes_all_open()}
			</mm-button>
		</mm-empty-state>
	{/if}
{:else if loadError?.kind === 'access'}
	<NoAccess thing={m.changes_thing()} level={chat ? 3 : 1} />
{:else if loadError}
	<mm-callout tone="danger" heading={loadError.text}>
		<mm-button slot="actions" size="sm" variant="secondary" onclick={() => look()}>
			{m.common_retry()}
		</mm-button>
	</mm-callout>
{:else if !change || !phase}
	<div class="mm-stack">
		<mm-skeleton shape="heading"></mm-skeleton>
		<mm-skeleton count={5}></mm-skeleton>
	</div>
{:else}
	{@const pill = pillOf(phase, change)}
	<div class="mm-stack">
		<div role="status" class="mm-visually-hidden">{said}</div>
		{#if newer}
			<mm-callout tone="warning" urgent heading={m.changes_newer()}>
				{m.changes_newer_body()}
				<mm-button slot="actions" size="sm" variant="secondary" onclick={showNewer}>
					{m.changes_newer_show()}
				</mm-button>
			</mm-callout>
		{/if}
		{#if note}
			<mm-callout tone={note.tone} urgent heading={note.heading ?? ''}>
				{visible(note.text)}
			</mm-callout>
		{/if}

		<!-- Drawn afresh when the element would otherwise say the wrong word for where the change went -->
		<div class="card" tabindex="-1" bind:this={card}>
			{#key NATIVE[phase] ?? phase}
				<mm-change-request
					level={chat ? 3 : 1}
					kicker={phase === 'undone'
						? undoneKicker(change)
						: changeKicker({ status: KICKER[phase], destructive: change.risk >= 3 })}
					{heading}
					state={NATIVE[phase] ?? 'dismissed'}
					destructive={change.risk >= 3}
					busy={!!doing || !!chat?.busy}
					approve-label={doing === 'approve' ? m.changes_approving() : m.changes_approve()}
					decline-label={mine ? m.changes_cancel_request() : m.assistant_change_decline()}
					class:no-approve={!mayApproveNow}
					class:no-decline={!mayDecline}
					class:own-outcome={!NATIVE[phase]}
					class:pending={NATIVE[phase] === 'pending'}
					onmm-approve={approve}
					onmm-decline={() => {
						if (chat) return decline();
						declineReason = '';
						declineOpen = true;
					}}
				>
					<div class="body">
						<!-- Not in the element's own slot for a reason, which adds a tag that says what the label says -->
						{#if !chat}{@render modelReason(change)}{/if}
						{#if phase === 'held' && isStarting(change)}
							<mm-callout tone="info" heading={m.changes_starting()}>
								{m.changes_starting_body()}
							</mm-callout>
						{:else if phase === 'held'}
							<mm-callout tone="warning" heading={m.changes_held()}>{visible(why)}</mm-callout>
						{:else if phase === 'others' && iApproved}
							<mm-callout tone="info" heading={m.changes_you_approved({ count: left })}
							></mm-callout>
						{:else if phase === 'others' && whyNotMe}
							<mm-callout tone="info" heading={m.changes_waiting_others()}>
								{visible(why)}
							</mm-callout>
						{:else if phase === 'running'}
							<mm-callout tone="info" heading={m.changes_running()}>
								{m.changes_running_body()}
							</mm-callout>
						{:else if phase === 'unknown'}
							<mm-callout tone="warning" heading={m.changes_unknown()}>
								<div class="lines">
									<span>{m.changes_unknown_body()}</span>
									{#if change.error}<LongText text={change.error} />{/if}
								</div>
							</mm-callout>
						{:else if phase === 'failed' || phase === 'refused'}
							<mm-callout
								tone="danger"
								heading={phase === 'failed' ? m.changes_failed() : m.changes_refused()}
							>
								<LongText text={change.error ?? ''} />
							</mm-callout>
						{:else if phase === 'stale'}
							<mm-callout tone="warning" heading={m.changes_stale()}>
								<div class="lines">
									<span>{m.changes_stale_body()}</span>
									{#if change.error}<LongText text={change.error} />{/if}
								</div>
							</mm-callout>
						{:else if phase === 'declined' || phase === 'cancelled'}
							<mm-callout
								tone="info"
								heading={(phase === 'cancelled' ? m.changes_cancelled_by : m.changes_declined_by)({
									name: visible(actorName(change.decided_by))
								})}
							>
								{#if change.error}<LongText text={change.error} />{/if}
							</mm-callout>
						{:else if phase === 'expired'}
							<mm-callout tone="info" heading={m.changes_expired()}>
								{m.changes_expired_body()}
							</mm-callout>
						{/if}

						{#if hasLongSummary(change)}
							<div class="said">
								<span class="label">{m.changes_summary()}</span>
								<LongText text={change.summary} />
							</div>
						{/if}
						<!-- Marmot's own reason for an undo says no more than the link to what it undoes -->
						{#if change.reason.text && change.reason.written_by !== 'model' && !(change.undo_of && change.reason.written_by === 'marmot')}
							<LongText text={change.reason.text} />
						{/if}
						{#if shownPlan}<ChangeValues plan={shownPlan} />{/if}
						{#if phase === 'done' && change.result?.summary && change.result.summary !== change.summary}
							<div class="said">
								<span class="label">{m.changes_result()}</span>
								<LongText text={change.result.summary} />
							</div>
						{/if}

						<mm-description-list>
							<mm-description term={m.changes_target()}>
								<LongText text={change.target} limit={200} />
								<mm-text variant="mono-dense" tone="secondary">
									{visible(change.target_kind)}
								</mm-text>
							</mm-description>
							<mm-description term={m.changes_pipeline()}>
								{#if change.pipeline_id}
									<mm-link href={resolve('/runs/[id]', { id: change.pipeline_id })}>
										{visible(change.source)}
									</mm-link>
								{:else}{visible(change.source)}{/if}
							</mm-description>
							{#if !chat || isOpen(change)}
								<mm-description term={m.changes_risk()}>{riskLine(change)}</mm-description>
							{/if}
							{#if !chat || !mine}
								<mm-description term={m.changes_asked_by()}>
									{#if change.task_name && change.task_id && !change.undo_of}
										<mm-link href={resolve('/agents/[id]', { id: change.task_id })}>
											<bdi>{visible(change.task_name)}</bdi>
										</mm-link>
										{m.changes_asked_for({ name: visible(change.run_as.name) })}
									{:else}
										<bdi>{askerName(change)}</bdi>
									{/if}
									· {formatStamp(change.proposed_at)}
								</mm-description>
							{/if}
							{#if isOpen(change) && phase !== 'expired'}
								<mm-description term={m.changes_waits_for()}>{waitsFor}</mm-description>
							{/if}
							{#if change.approvals_required > 1 || change.approvals.length}
								<mm-description term={m.changes_approvals()}>
									{m.changes_approvals_of({
										given: change.approvals.length,
										needed: change.approvals_required
									})}
									{#if change.approvals.length}
										· {change.approvals.map((a) => visible(a.username)).join(', ')}
									{/if}
								</mm-description>
							{/if}
							{#if isOpen(change) && phase !== 'expired'}
								<mm-description term={m.changes_expires()}>
									{until(change.expires_at, now)}
									{#if change.approval_expires_at}
										· {m.changes_window({ when: until(change.approval_expires_at, now) })}
									{/if}
								</mm-description>
							{/if}
							{#if isOpen(change) && change.approver_record?.joined.length}
								<mm-description term={m.changes_record_joined()}>
									{names(change.approver_record.joined)}
								</mm-description>
							{/if}
							{#if isOpen(change) && change.approver_record?.left.length}
								<mm-description term={m.changes_record_left()}>
									{names(change.approver_record.left)}
								</mm-description>
							{/if}
							{#if isOpen(change) && change.approver_record?.deactivated.length}
								<mm-description term={m.changes_record_deactivated()}>
									{names(change.approver_record.deactivated)}
								</mm-description>
							{/if}
						</mm-description-list>

						{#if change.undo_of}{@render other(change.undo_of, m.changes_link_undo_of())}{/if}
						{#if change.undone_by}{@render other(change.undone_by, m.changes_link_undone_by())}{/if}
						{#if change.undo_waiting}
							{@render other(change.undo_waiting, m.changes_link_undo_waiting())}
						{/if}

						<!-- Everything the tool is given, as it is sent, and never shortened -->
						<mm-disclosure summary={m.assistant_change_details()} flush>
							<div class="lines">
								{#if chat}{@render modelReason(change)}{/if}
								<mm-text variant="dense" tone="secondary" block>
									{m.changes_exact({ tool: toolName(change) })}
								</mm-text>
								<mm-code-sample
									language="json"
									wrap
									code={exactJson({ tool: change.action, params: change.params ?? {} })}
								></mm-code-sample>
								{#if change.plan_receipt}
									<mm-text variant="dense" tone="secondary" block>
										{m.changes_receipt_plan()}
									</mm-text>
									<mm-code-sample language="json" wrap code={exactJson(change.plan_receipt)}
									></mm-code-sample>
								{/if}
								{#if change.execute_receipt}
									<mm-text variant="dense" tone="secondary" block>
										{m.changes_receipt_run()}
									</mm-text>
									<mm-code-sample language="json" wrap code={exactJson(change.execute_receipt)}
									></mm-code-sample>
								{/if}
							</div>
						</mm-disclosure>

						{#if warnings.length}
							<mm-callout tone="warning" heading={warningsHeading(phase)}>
								<ul class="warnings">
									{#each warnings as warning (warning)}<li><LongText text={warning} /></li>{/each}
								</ul>
							</mm-callout>
						{/if}

						{#if mayApproveNow && needs(change.can.approve, 'confirm_name')}
							<div class="typed">
								<mm-text variant="dense" block>{m.changes_name_why()}</mm-text>
								<code dir="auto">{change.confirm_name}</code>
								<mm-text-field
									bind:this={nameField}
									label={m.changes_name_label()}
									value={typed}
									error={typedError}
									autocomplete="off"
									spellcheck="false"
									onmm-input={(e: CustomEvent<{ value: string }>) => {
										typed = e.detail.value;
										typedError = '';
									}}
								></mm-text-field>
							</div>
						{/if}
					</div>

					{#if !NATIVE[phase]}
						<mm-status-pill slot="meta" status={pill.status} icon={pill.icon}>
							{pill.label}
						</mm-status-pill>
					{/if}
					{#if mayReplan}
						<mm-button
							slot="meta"
							size="sm"
							variant={phase === 'stale' ? 'primary' : 'ghost'}
							icon="refresh"
							loading={doing === 'replan'}
							disabled={!!doing}
							onclick={replan}
						>
							{m.changes_replan()}
						</mm-button>
					{/if}
					{#if change.can.undo.allowed}
						<mm-button
							slot="meta"
							size="sm"
							variant="ghost"
							icon="undo"
							loading={doing === 'undo'}
							disabled={!!doing}
							onclick={undo}
						>
							{m.assistant_change_undo()}
						</mm-button>
					{:else if phase === 'done' && !change.undo_waiting}
						<mm-text slot="meta" variant="dense" tone="secondary">{change.can.undo.reason}</mm-text>
					{/if}
					{#if chat}
						<mm-button
							slot="meta"
							size="sm"
							variant="text"
							href={resolve('/actions/[id]', { id: change.id })}
						>
							{m.changes_open()}
						</mm-button>
					{/if}
				</mm-change-request>
			{/key}
		</div>

		<!-- That it was asked for, by whom and when, is on the card already -->
		{#if !chat && events.some((e) => e.kind !== 'proposed')}
			<mm-section level={2} heading={m.changes_history()}>
				<ChangeHistory {events} cancelled={phase === 'cancelled'} />
			</mm-section>
		{/if}
	</div>

	<mm-dialog
		size="sm"
		open={declineOpen}
		heading={mine ? m.changes_cancel_heading() : m.changes_decline_heading()}
		description={m.changes_decline_body()}
		onmm-close={() => (declineOpen = false)}
	>
		<mm-textarea
			label={m.changes_decline_reason()}
			value={declineReason}
			maxlength={1000}
			rows={3}
			onmm-input={(e: CustomEvent<{ value: string }>) => (declineReason = e.detail.value)}
		></mm-textarea>
		<mm-button slot="footer" variant="secondary" onclick={() => (declineOpen = false)}>
			{m.changes_keep()}
		</mm-button>
		<mm-button slot="footer" variant="primary" onclick={decline}>
			{mine ? m.changes_cancel_request() : m.changes_decline()}
		</mm-button>
	</mm-dialog>
{/if}

<style>
	/* The element sets what follows its buttons in a line with nothing between */
	mm-change-request > [slot='meta'] {
		margin-inline-end: var(--space-2);
	}
	.card:focus {
		outline: none;
	}
	/* The element stacks its parts; here its own buttons share a row with the ones that follow, such as Plan again and Undo */
	mm-change-request::part(request) {
		flex-flow: row wrap;
		align-items: center;
	}
	mm-change-request::part(kicker),
	mm-change-request::part(heading),
	mm-change-request::part(reason),
	mm-change-request::part(body) {
		flex: 0 0 100%;
		box-sizing: border-box;
	}
	mm-change-request::part(meta) {
		margin-block-start: var(--space-1);
	}
	mm-change-request.no-approve.no-decline.pending::part(actions),
	mm-change-request.own-outcome::part(actions),
	mm-change-request.no-approve::part(approve),
	mm-change-request.no-decline::part(decline) {
		display: none;
	}
	.body,
	.lines,
	.said,
	.typed {
		display: grid;
		gap: var(--space-2);
		min-inline-size: 0;
		overflow-wrap: anywhere;
	}
	.body {
		gap: var(--space-4);
	}
	/* Set apart from what Marmot says itself */
	.model {
		padding-inline-start: var(--space-3);
		border-inline-start: 1px solid var(--mm-control-border);
		color: var(--mm-text-2);
	}
	.label {
		color: var(--mm-text-3);
	}
	.typed code {
		justify-self: start;
		padding-inline: var(--space-2);
		font: var(--text-mono-dense);
		user-select: all;
	}
	.typed mm-text-field {
		max-inline-size: 24rem;
	}
	.warnings {
		display: grid;
		gap: var(--space-1);
		margin: 0;
		padding-inline-start: var(--space-4);
		list-style: disc;
	}
</style>
