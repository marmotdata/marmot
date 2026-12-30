<script lang="ts">
	import '@marmotdata/elements/change-request.js';
	import '@marmotdata/elements/code-sample.js';
	import { onMount, tick, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import type { ChangeRequestState } from '@marmotdata/elements/classes/change-request.js';
	import { m } from '#lib/paraglide/messages.js';
	import { auth } from '#lib/stores/auth.ts';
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
		type Approval,
		type Card,
		type Change,
		type ChangeEvent
	} from '#lib/changes/api.ts';
	import {
		actorName,
		canUndo,
		approverNames,
		askedBy,
		askerName,
		changeTitle,
		couldApprove,
		exactJson,
		hasLongSummary,
		isStopped,
		isOpen,
		isStarting,
		needs,
		type Phase,
		phaseOf,
		pillOf,
		riskWords,
		goesRound,
		worst,
		shownValues,
		toolName,
		undoWords,
		until,
		visible,
		titleSays,
		warningsHeading,
		whoAsks
	} from '#lib/changes/view.ts';
	import { discoverPath, discoverPathname } from '#lib/mrn.ts';
	import { refreshWaitingChanges } from '#lib/changes/waiting.ts';
	import { formatStamp } from '#components/runs/pipeline.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';
	import ChangeHistory from './ChangeHistory.svelte';
	import ChangeValues from './ChangeValues.svelte';
	import { stillness } from '#lib/changes/still.ts';
	import LongText from './LongText.svelte';

	/** The change's card in Ask Marmot: the same decisions, sent through the conversation so Marmot hears of them, and without what the change's own page has room for. */
	interface InChat {
		/** The change as the conversation has it; left out when it is gone or not this person's to see. */
		change?: Change;
		/** What it was called, for when it cannot be shown. */
		title: string;
		/** Marmot is answering, so nothing can be decided. */
		busy: boolean;
		approve: (version: string, said: Approval) => Promise<Change>;
		decline: () => Promise<Change>;
		undo: () => Promise<Change>;
	}

	// One change someone or something asked for through a plugin's tool: what it does, who it waits for and what became of it. The buttons follow what the API says this person may do, and an approval names the plan that was on screen.
	let {
		id,
		ontitle,
		chat,
		inList = false,
		opened = false,
		above = '',
		ondecided
	}: {
		id: string;
		ontitle?: (title: string) => void;
		chat?: InChat;
		/** Opened in a list of changes, which has its own headings. */
		inList?: boolean;
		/** Someone just opened it here, so it takes the focus their press leaves behind. */
		opened?: boolean;
		/** What stands above it in a list. When that changes, the card may move under the pointer. */
		above?: string;
		ondecided?: () => void;
	} = $props();

	const POLL_SOON_MS = 3000;
	const POLL_MS = 15_000;

	// A card that takes another's place lies under a pointer that was aimed at that one
	const place = stillness();
	$effect(() => {
		void above;
		place.moved();
	});

	type Doing = '' | 'approve' | 'decline' | 'replan' | 'undo' | 'explain';
	/** They are asked whether it is them, so nothing runs yet. */
	let confirming = $state(false);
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
	let again = $state(false);
	let typedError = $state('');
	let reason = $state('');
	let reasonError = $state('');
	/** Set once the viewer declined it here, for saying why if they care to. */
	let explain = $state<'' | 'offered' | 'open'>('');
	let whyDeclined = $state('');
	let now = $state(Date.now());
	let said = $state('');
	let whyField = $state<HTMLElement | null>(null);
	let nameField = $state<HTMLElement | null>(null);
	let reasonField = $state<HTMLElement | null>(null);
	let card = $state<HTMLElement | null>(null);

	let nested = $derived(!!chat || inList);
	let phase = $derived<Phase | null>(change ? phaseOf(change, now) : null);
	let mine = $derived(!!change && askedBy(change, auth.getCurrentUserId()));
	/** Whoever an agent runs as did not ask for its change, so they decline it like anyone else. */
	let takesBack = $derived(mine && !!change && (!change.task_name || !!change.undo_of));
	let mayApproveNow = $derived(!!change?.can.approve.allowed && phase === 'yours' && !newer);
	let offered = $derived(
		mayApproveNow && change?.can.dont_ask_again?.allowed ? change.can.dont_ask_again : null
	);
	let waits = $derived(!!change && isOpen(change) && phase !== 'expired');
	let mayDecline = $derived(
		!!change?.can.reject.allowed && !!change && isOpen(change) && phase !== 'expired'
	);
	let heading = $derived(change ? changeTitle(change) : '');
	/** What the title says already, which is then kept for Details. */
	let did = $derived(change?.result ?? change?.plan);
	let inTitle = $derived(
		change
			? titleSays(change, changeTitle({ ...change, undo_of: undefined }), did)
			: { values: false, target: false }
	);
	// Its title says what it did, so an undone one is not turned round beside it
	let shownPlan = $derived(
		change && phase ? (inTitle.values ? did : shownValues(change, phase)) : undefined
	);
	let warnings = $derived([
		...new Set([
			// Once it ran, or did not, what the plan warned of is over
			...((waits || phase === 'running' ? change?.plan?.warnings : undefined) ?? []),
			...(change?.result?.warnings ?? [])
		])
	]);
	let roundIt = $derived(change?.path === 'break_glass');
	/** An agent's own words on why, which whoever approves its change needs. In chat they are in the conversation. */
	let agentsReason = $derived(
		waits && change?.task_name && change.reason.written_by === 'model' ? change.reason.text : ''
	);
	let inAdvance = $derived(change?.approval_rule === 'standing');
	/** What the catalog says manages the target, or what the change goes through to reach another. */
	let managers = $derived([
		...new Set(
			(change?.path_evidence ?? []).flatMap((e) => (e.manager ? [visible(e.manager)] : []))
		)
	]);
	/** Something that recovers by itself leaves nothing for a manager to undo. */
	let mayBeUndone = $derived(waits && !roundIt && change?.reversibility !== 'self_healing');
	let managed = $derived([...new Set((change?.path_evidence ?? []).map((e) => visible(e.says)))]);
	/** Set once the approvals given so far ran out, which the server records within a minute. */
	let lapsed = $derived(
		!!change?.approval_expires_at &&
			isOpen(change) &&
			new Date(change.approval_expires_at).getTime() <= now
	);
	let counted = $derived(lapsed ? [] : (change?.approvals ?? []));
	let left = $derived(change ? change.approvals_required - counted.length : 0);
	let approvedBy = $derived(
		(change?.approvals ?? []).map((a) => visible(a.name || a.username)).join(', ')
	);
	/** Whether approvals were given and the last one did not come in time, as the log has it. */
	let ranOut = $derived(
		!!change &&
			isOpen(change) &&
			(lapsed ||
				(!change.approvals.length &&
					events.findLast((e) =>
						['approved', 'approval_window_closed', 'replanned'].includes(e.kind)
					)?.kind === 'approval_window_closed'))
	);
	let iApproved = $derived(counted.some((a) => a.user_id === auth.getCurrentUserId()));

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
		if (next.version !== change?.version || before !== phaseOf(next)) place.moved();
		// The conversation has the change without its card
		if (!next.card && change?.card && next.version === change.version)
			next = { ...next, card: change.card };
		if (next.version !== change?.version) again = false;
		reasonError = '';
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
		place.moved();
		change = newer;
		newer = null;
		note = null;
		typed = '';
		typedError = '';
		again = false;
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
			case 'reason_required':
				await look(true);
				reasonError = m.changes_reason_missing();
				await tick();
				reasonField?.focus();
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
		await focusCard();
	}

	/** Runs one decision at a time. A second click while one is under way does nothing. */
	async function act(what: Doing, signIn: boolean, run: (shown: Change) => Promise<Change>) {
		if (doing || !change || chat?.busy || !place.still()) return;
		const shown = change;
		doing = what;
		note = null;
		try {
			// Straight from the click, before anything else is awaited, so the browser lets the window open
			confirming = signIn;
			if (signIn && !(await confirmIdentity({ kind: 'approve', name: heading }))) {
				void focusCard();
				return;
			}
			confirming = false;
			signInAgain = false;
			const next = await run(shown);
			if (next.id !== id) {
				void refreshWaitingChanges(true);
				await goto(resolve('/actions/[id]', { id: next.id }), { state: { opened: true } });
				return;
			}
			typed = '';
			take(next, true);
			ondecided?.();
			if (!change?.card) void look(true);
			await readLog();
			void focusCard();
		} catch (e) {
			await failed(e);
		} finally {
			doing = '';
			confirming = false;
			void refreshWaitingChanges(true);
		}
	}

	function approve() {
		if (!change || !mayApproveNow || !place.still()) return;
		typedError = '';
		if (needs(change.can.approve, 'confirm_name') && !typed) {
			typedError = m.changes_name_missing();
			nameField?.focus();
			return;
		}
		if (needs(change.can.approve, 'reason') && !reason.trim()) {
			reasonError = m.changes_reason_missing();
			reasonField?.focus();
			return;
		}
		const forGood = again && !!offered;
		const signIn =
			needs(change.can.approve, 'recent_sign_in') || (forGood && needs(offered, 'recent_sign_in'));
		const said: Approval = {
			typed: typed || undefined,
			reason: reason.trim() || undefined,
			dont_ask_again: forGood || undefined
		};
		void act('approve', signInAgain || signIn, async (shown) => {
			const next = await (chat
				? chat.approve(shown.version, said)
				: approveChange(shown.id, shown.version, said));
			// On that page it is in the list right below
			if (forGood && page.route.id !== '/actions')
				note = { tone: 'info', heading: m.changes_again_set(), text: m.changes_again_set_body() };
			return next;
		});
	}

	function decline() {
		const declines = !takesBack;
		void act('decline', false, async (shown) => {
			const next = await (chat ? chat.decline() : declineChange(shown.id));
			if (declines && next.status === 'rejected' && !next.error) explain = 'offered';
			return next;
		});
	}

	function explainIt() {
		const reason = whyDeclined.trim();
		if (!reason) return;
		void act('explain', false, async (shown) => {
			const next = await declineChange(shown.id, reason);
			explain = '';
			return next;
		});
	}

	const replan = () => act('replan', false, (shown) => replanChange(shown.id));
	const undo = () =>
		act('undo', signInAgain || !!change?.can.undo.needs?.includes('recent_sign_in'), (shown) =>
			chat ? chat.undo() : undoChange(shown.id)
		);

	/** What the people in its log are called, where the change says. */
	let people = $derived.by(() => {
		const out: Record<string, string> = {};
		for (const a of change?.approvals ?? []) if (a.name) out[a.username] = a.name;
		const asked = events.find((e) => e.kind === 'proposed' || e.kind === 'undo_proposed')?.actor;
		if (change && asked?.startsWith('user:')) out[actorName(asked)] = askerName(change);
		if (change?.decided_by && change.decided_by_name)
			out[actorName(change.decided_by)] = change.decided_by_name;
		return out;
	});

	const names = (accounts: Account[]) => accounts.map((a) => visible(a.username)).join(', ');

	let waitsFor = $derived.by(() => {
		if (!change) return '';
		const named = approverNames(change);
		if (named.length) return named.map(visible).join(', ');
		const may = change.waits_for ?? [];
		return may.length
			? m.changes_waits_for_named({ names: may.map(visible).join(', ') })
			: m.changes_waits_for_default();
	});

	let mayReplan = $derived(
		!!change?.can.replan.allowed &&
			(phase === 'stale' || phase === 'declined' || change.can.approve.code === 'plan_again')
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

	/** Whether someone who declined a moment ago may still write why or take it back. */
	const stillMoves = () =>
		phase === 'declined' &&
		!explain &&
		now - new Date(change?.decided_at ?? 0).getTime() < 5 * 60_000;

	onMount(() => {
		if (!change?.card)
			void look().then(() => {
				if (opened) void focusCard();
			});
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
			const open = soon || !change || isOpen(change) || stillMoves();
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

{#snippet affected(card: Card)}
	{@const deps = card.dependents}
	{#if !deps && !auth.hasPermission('assets', 'view')}
		{m.changes_affects_hidden()}
	{:else if !deps}
		{m.changes_affects_unknown()}
	{:else if !deps.count && !deps.unsure}
		{m.changes_affects_nothing()}
	{:else}
		{#each deps.assets as asset, i (asset.mrn)}
			{@const path = discoverPath(asset.mrn)}
			{i ? ', ' : ''}{#if path}<mm-link href={resolve(discoverPathname(path))}>
					{visible(asset.name)}
				</mm-link>{:else}{visible(asset.name)}{/if}{/each}
		{#if deps.count > deps.assets.length}
			{m.changes_affects_more({ count: deps.count - deps.assets.length })}
		{/if}
		{#if deps.unsure}{deps.count ? ', ' : ''}{m.changes_affects_unsure({ count: deps.unsure })}{/if}
	{/if}
{/snippet}

{#snippet target(c: Change)}
	<mm-description term={m.changes_target()}>
		<LongText text={c.target} limit={200} />
	</mm-description>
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
	<NoAccess thing={m.changes_thing()} level={nested ? 3 : 1} />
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
					level={nested ? 3 : 1}
					kicker={whoAsks(change, waits, auth.getCurrentUserId())}
					{heading}
					state={NATIVE[phase] ?? 'dismissed'}
					destructive={change.risk >= 3 && !canUndo(change)}
					busy={!!doing || !!chat?.busy}
					approve-label={doing === 'approve' && !confirming
						? m.changes_approving()
						: m.changes_approve()}
					decline-label={takesBack ? m.changes_cancel_request() : m.assistant_change_decline()}
					class:person={!change.task_name || !!change.undo_of}
					class:no-approve={!mayApproveNow}
					class:no-decline={!mayDecline}
					class:own-outcome={!NATIVE[phase] || (phase === 'declined' && !explain)}
					class:pending={NATIVE[phase] === 'pending'}
					onmm-approve={approve}
					onmm-decline={decline}
				>
					<div class="body">
						{#if phase === 'held' && isStarting(change)}
							<mm-callout tone="info" heading={m.changes_starting()}>
								{m.changes_starting_body()}
							</mm-callout>
						{:else if phase === 'held'}
							<mm-callout
								tone="warning"
								heading={isStopped(change) ? m.changes_paused_heading() : m.changes_held()}
							>
								{isStopped(change) ? m.changes_stopped_waits() : visible(why)}
							</mm-callout>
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
						{:else if phase === 'cancelled' || (phase === 'declined' && !explain)}
							<mm-callout
								tone="info"
								heading={(phase === 'cancelled' ? m.changes_cancelled_by : m.changes_declined_by)({
									name: visible(change.decided_by_name || actorName(change.decided_by))
								})}
							>
								{#if change.error}<LongText text={change.error} />{/if}
							</mm-callout>
						{:else if phase === 'expired'}
							<mm-callout tone="info" heading={m.changes_expired()}>
								{m.changes_expired_body()}
							</mm-callout>
						{/if}

						{#if ranOut && phase !== 'held'}
							<mm-callout tone="info" heading={m.changes_event_window_closed()}>
								{m.changes_window_closed_body()}
							</mm-callout>
						{/if}

						<!-- The chat's card says this itself, above this one -->
						{#if change.undo_unknown && !chat}
							<mm-callout tone="warning" heading={m.assistant_change_undo_unknown()}>
								{m.assistant_change_undo_unknown_body()}
							</mm-callout>
						{/if}

						{#if waits && roundIt}
							<mm-callout
								tone="warning"
								heading={managers.length
									? m.changes_round({ names: managers.join(', ') })
									: m.changes_round_unknown()}
							>
								{m.changes_round_body()}
							</mm-callout>
						{/if}

						{#if hasLongSummary(change)}<LongText text={change.summary} />{/if}
						<!-- Marmot's own reason for an undo says no more than the link to what it undoes -->
						{#if change.reason.text && change.reason.written_by !== 'model' && !(change.undo_of && change.reason.written_by === 'marmot')}
							<LongText text={change.reason.text} />
						{/if}
						{#if shownPlan && !inTitle.values}<ChangeValues plan={shownPlan} />{/if}
						{#if phase === 'done' && change.result?.summary && change.result.summary !== change.summary}
							<LongText text={change.result.summary} />
						{/if}

						<mm-description-list>
							{#if !inTitle.target}{@render target(change)}{/if}
							{#if waits && change.approval_reason}
								<mm-description term={m.changes_approval_because()}>
									<LongText text={change.approval_reason} limit={200} />
								</mm-description>
							{/if}
							{#if agentsReason}
								<mm-description term={m.changes_reason_agent()}>
									<LongText text={agentsReason} limit={200} />
								</mm-description>
							{/if}
							{#if inAdvance && change.approvals.length}
								<mm-description term={m.changes_event_rule_applied()}>
									{m.changes_by({ name: approvedBy })}
								</mm-description>
							{/if}
							{#if waits}
								{#each change.approvals.filter((a) => a.reason) as a (a.user_id)}
									<mm-description
										term={m.changes_reason_by({ name: visible(a.name || a.username) })}
									>
										<LongText text={a.reason ?? ''} limit={200} />
									</mm-description>
								{/each}
								{#if change.card}
									<mm-description term={m.changes_affects()}>
										{@render affected(change.card)}
									</mm-description>
									{#if change.card.owners.length}
										<mm-description term={m.changes_owner()}>
											{change.card.owners.map(visible).join(', ')}
										</mm-description>
									{/if}
								{/if}
								{#if managed.length && mayBeUndone}
									<mm-description term={m.changes_managed()}>
										<div class="lines">
											{#if managers.length}
												<LongText
													text={(managers.length > 1
														? m.changes_managed_undo_all
														: m.changes_managed_undoes)({ names: managers.join(', ') })}
												/>
											{:else}
												{#each managed as line (line)}<LongText text={line} />{/each}
											{/if}
										</div>
									</mm-description>
								{/if}
								{#if change.risk >= 2 && !goesRound(change)}
									<mm-description term={m.changes_risk()}>{riskWords(change.risk)}</mm-description>
								{/if}
								<mm-description term={m.changes_undo()}>
									<span class:final={!canUndo(change)}>
										{visible(change.card?.undo || undoWords(change.reversibility))}
									</span>
								</mm-description>
								{#if phase !== 'yours'}
									<mm-description term={m.changes_waits_for()}>{waitsFor}</mm-description>
								{/if}
								{#if change.approvals_required > 1}
									<mm-description term={m.changes_approvals()}>
										{mayApproveNow && counted.length && left === 1
											? m.changes_approvals_yours_runs({ names: approvedBy })
											: m.changes_approvals_of({
													given: counted.length,
													needed: change.approvals_required
												})}
										{#if change.approval_expires_at && !lapsed}
											· {m.changes_window({ when: until(change.approval_expires_at, now) })}
										{/if}
									</mm-description>
								{/if}
							{/if}
						</mm-description-list>

						{#if warnings.length}
							<mm-callout tone="warning" heading={warningsHeading(phase)}>
								<ul class="warnings">
									{#each warnings as warning (warning)}<li><LongText text={warning} /></li>{/each}
								</ul>
							</mm-callout>
						{/if}

						{#if change.undone_by}{@render other(change.undone_by, m.changes_link_undone_by())}{/if}
						{#if change.undo_waiting}
							{@render other(change.undo_waiting, m.changes_link_undo_waiting())}
						{/if}

						{#if mayApproveNow && needs(change.can.approve, 'confirm_name')}
							<div class="typed">
								<mm-text-field
									bind:this={nameField}
									label={m.changes_name_label({ name: visible(change.confirm_name ?? '') })}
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
						{#if mayApproveNow && needs(change.can.approve, 'reason')}
							<div class="typed">
								<mm-text-field
									bind:this={reasonField}
									label={m.changes_reason_needed()}
									value={reason}
									error={reasonError}
									onmm-input={(e: CustomEvent<{ value: string }>) => {
										reason = e.detail.value;
										reasonError = '';
									}}
								></mm-text-field>
							</div>
						{/if}
						{#if explain === 'open'}
							<form
								class="why"
								onsubmit={(e) => {
									e.preventDefault();
									void explainIt();
								}}
							>
								<mm-text-field
									bind:this={whyField}
									label={m.changes_decline_reason()}
									value={whyDeclined}
									onmm-input={(e: CustomEvent<{ value: string }>) => (whyDeclined = e.detail.value)}
								></mm-text-field>
								<mm-button
									type="submit"
									variant="secondary"
									loading={doing === 'explain'}
									disabled={!!doing || !whyDeclined.trim()}
								>
									{m.common_save()}
								</mm-button>
							</form>
						{/if}
						{#if offered}
							<mm-checkbox
								label={m.changes_again()}
								description={visible(change.can.dont_ask_again_says ?? '')}
								checked={again}
								disabled={!!doing}
								onmm-change={(e: CustomEvent<{ checked: boolean }>) => (again = e.detail.checked)}
							></mm-checkbox>
						{/if}
					</div>

					{#if !NATIVE[phase]}
						<mm-status-pill slot="meta" status={pill.status} icon={pill.icon}>
							{pill.label}
						</mm-status-pill>
					{/if}
					{#if explain === 'offered' && phase === 'declined'}
						<mm-button
							slot="meta"
							size="sm"
							variant="ghost"
							onclick={async () => {
								explain = 'open';
								await tick();
								whyField?.focus();
							}}
						>
							{m.changes_decline_add_reason()}
						</mm-button>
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
					{:else if phase === 'done' && !change.undo_waiting && change.reversibility !== 'self_healing' && change.can.undo.code !== 'paused'}
						<mm-text slot="meta" variant="dense" tone="secondary">{change.can.undo.reason}</mm-text>
					{/if}
					<mm-disclosure slot="meta" class="details" summary={m.assistant_change_details()} flush>
						<div class="body">
							{#if !agentsReason}{@render modelReason(change)}{/if}
							{#if inTitle.values && shownPlan}<ChangeValues plan={shownPlan} />{/if}
							{#if change.undo_of}{@render other(change.undo_of, m.changes_link_undo_of())}{/if}
							<mm-description-list>
								{#if inTitle.target}{@render target(change)}{/if}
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
								<mm-description term={m.changes_pipeline()}>
									{#if change.pipeline_id}
										<mm-link href={resolve('/runs/[id]', { id: change.pipeline_id })}>
											{visible(change.source)}
										</mm-link>
									{:else}{visible(change.source)}{/if}
								</mm-description>
								{#if waits && managed.length && (managers.length || !mayBeUndone)}
									<mm-description term={m.changes_managed()}>
										<div class="lines">
											{#each managed as line (line)}<LongText text={line} />{/each}
										</div>
									</mm-description>
								{/if}
								{#if waits && change.card?.how}
									<mm-description term={m.changes_how()}>
										{visible(change.card.how)}
									</mm-description>
								{/if}
								{#if change.risk < 2 || !waits || goesRound(change)}
									<mm-description term={m.changes_risk()}>
										{worst(change)}
									</mm-description>
								{/if}
								{#if change.approvals.length && !inAdvance}
									<mm-description term={m.changes_event_approved()}>
										{approvedBy}
									</mm-description>
								{/if}
								{#if waits}
									<mm-description term={m.changes_expires()}>
										{until(change.expires_at, now)}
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
							<!-- Everything the tool is given, as it is sent, and never shortened -->
							<div class="lines">
								<mm-text variant="dense" tone="secondary" block>
									{m.changes_exact({ tool: toolName(change) })}
								</mm-text>
								<mm-code-sample
									language="json"
									wrap
									code={exactJson({ tool: change.action, params: change.params ?? {} })}
								></mm-code-sample>
								{#if !nested && change.plan_receipt}
									<mm-text variant="dense" tone="secondary" block>
										{m.changes_receipt_plan()}
									</mm-text>
									<mm-code-sample language="json" wrap code={exactJson(change.plan_receipt)}
									></mm-code-sample>
								{/if}
								{#if !nested && change.execute_receipt}
									<mm-text variant="dense" tone="secondary" block>
										{m.changes_receipt_run()}
									</mm-text>
									<mm-code-sample language="json" wrap code={exactJson(change.execute_receipt)}
									></mm-code-sample>
								{/if}
							</div>
							{#if nested}
								<mm-link href={resolve('/actions/[id]', { id: change.id })}>
									{m.changes_open()}
								</mm-link>
							{/if}
						</div>
					</mm-disclosure>
				</mm-change-request>
			{/key}
		</div>

		<!-- That it was asked for, by whom and when, is on the card already -->
		{#if !nested && events.some((e) => e.kind !== 'proposed')}
			<mm-section level={2} heading={m.changes_history()}>
				<ChangeHistory {events} {people} cancelled={phase === 'cancelled'} />
			</mm-section>
		{/if}
	</div>
{/if}

<style>
	/* The element sets what follows its buttons in a line with nothing between */
	mm-change-request > [slot='meta'] {
		margin-inline-end: var(--space-2);
	}
	.card:focus {
		outline: none;
	}
	/* The element draws a robot beside whoever asks, which only an agent is */
	mm-change-request.person::part(kicker) {
		margin-inline-start: calc(-16px - var(--space-1));
		clip-path: inset(0 0 0 calc(16px + var(--space-1)));
	}
	/* Pressed and still under the pointer, it would lose its fill and its words with it */
	mm-change-request[busy]::part(approve) {
		pointer-events: none;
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
	/* So that Details has a row of its own under the buttons */
	mm-change-request::part(meta) {
		display: contents;
	}
	mm-change-request > .details {
		flex: 0 0 100%;
		margin-inline-end: 0;
	}
	.final {
		color: var(--mm-danger);
		font-weight: 600;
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
	.typed mm-text-field {
		max-inline-size: 24rem;
	}
	.why {
		display: flex;
		align-items: end;
		gap: var(--space-2);
	}
	.why mm-text-field {
		flex: 1;
		max-inline-size: 32rem;
	}
	.warnings {
		display: grid;
		gap: var(--space-1);
		margin: 0;
		padding-inline-start: var(--space-4);
		list-style: disc;
	}
</style>
