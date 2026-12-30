<script lang="ts">
	import { onMount } from 'svelte';
	import { Room } from '#lib/mm/room.svelte.ts';
	import { html, nothing } from 'lit';
	import '@marmotdata/elements/toolbar.js';
	import { replaceState } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import type { DataTableColumn } from '@marmotdata/elements/classes/data-table.js';
	import { m } from '#lib/paraglide/messages.js';
	import { setCrumbs } from '#lib/mm/index.ts';
	import {
		ChangeError,
		closeFollowUp,
		getChangeSettings,
		setChangesPaused,
		listChanges,
		listPipelineTools,
		type Change,
		type ChangeSettings
	} from '#lib/changes/api.ts';
	import { byUrgency, changeItem } from '#lib/agents/waiting.ts';
	import {
		actorName,
		askerName,
		changeTitle,
		phaseOf,
		pillOf,
		worst,
		isStopped,
		visible
	} from '#lib/changes/view.ts';
	import { waitingChanges } from '#lib/changes/waiting.ts';
	import { auth } from '#lib/stores/auth.ts';
	import { formatRelativeTime } from '#lib/utils/format.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { formatStamp } from '#components/runs/pipeline.ts';
	import StandingRules from '#components/changes/StandingRules.svelte';
	import { stillness } from '#lib/changes/still.ts';
	import WaitingChanges from '#components/changes/WaitingChanges.svelte';
	import { onAccessChange } from '#lib/iam/myAccess.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';

	// Every change someone or something asked for through a plugin's tool: the ones waiting for whoever is looking first, then all of them with the filters the API has
	setCrumbs([{ label: m.changes_title() }]);

	const PAGE_SIZE = 25;
	const WAITING_SHOWN = 10;
	const REFRESH_MS = 30_000;

	// What the filter offers, in the words the rows use, with the statuses each stands for
	const STATUSES: { value: string; label: () => string }[] = [
		{ value: 'pending,approving', label: m.changes_filter_open },
		{ value: 'executing', label: m.changes_state_running },
		{ value: 'succeeded', label: m.changes_state_done },
		{ value: 'failed', label: m.changes_filter_failed },
		{ value: 'refused', label: m.changes_state_refused },
		{ value: 'stale', label: m.changes_state_stale },
		{ value: 'rejected', label: m.changes_state_declined },
		{ value: 'expired', label: m.changes_state_expired },
		{ value: 'undone', label: m.changes_state_undone }
	];

	const asked = page.url.searchParams;
	let status = $state(STATUSES.find((s) => s.value === asked.get('status'))?.value ?? '');
	let pipeline = $state(asked.get('pipeline') ?? '');
	let search = $state(asked.get('search') ?? '');
	let pageNumber = $state(Math.max(1, Math.floor(Number(asked.get('page'))) || 1));

	let waiting = $state<Change[]>([]);
	let waitingTotal = $state(0);
	let toFollowUp = $state<Change[]>([]);
	let closing = $state('');
	let rows = $state<Change[]>([]);
	let total = $state(0);
	let loading = $state(true);
	let error = $state('');
	let forbidden = $state(false);
	let pipelines = $state<{ id: string; name: string }[]>([]);
	let settings = $state<ChangeSettings | null>(null);
	let stopping = $state(false);
	// The button of the next one slides under the pointer once one is closed
	const place = stillness();
	let head = $state<HTMLElement | null>(null);
	let gone = false;

	let filtered = $derived(!!(status || pipeline || search));
	// A change is on the page once: what waits for the viewer stands on its own and is left out below, until they look for something, and then what they look for is all there is
	let mine = $derived(filtered ? [] : waiting);
	let rest = $derived(rows.filter((r) => !mine.some((w) => w.id === r.id)));
	let onlyMine = $derived(
		!filtered && !loading && !error && total > 0 && total <= PAGE_SIZE && !rest.length
	);

	const href = (c: Change) => resolve('/actions/[id]', { id: c.id });
	// Undoing an agent's change is a person's own request
	const asker = (c: Change) => (!c.undo_of && c.task_name ? visible(c.task_name) : askerName(c));
	const pill = (c: Change) => {
		const p = pillOf(phaseOf(c), c);
		return html`<mm-status-pill style="flex:none" status=${p.status} icon=${p.icon ?? nothing}
			>${p.label}</mm-status-pill
		>`;
	};

	// On two lines where the column is too narrow for one, so a risk is never cut off before the part that matters
	const wrapped = (text: string) =>
		html`<span
			style="white-space:normal;display:-webkit-box;-webkit-box-orient:vertical;-webkit-line-clamp:2;overflow:hidden"
			>${text}</span
		>`;

	const columns: DataTableColumn<Change>[] = [
		{
			key: 'summary',
			header: m.changes_col_change(),
			width: 300,
			minWidth: 200,
			type: 'custom',
			href,
			render: (c) => wrapped(changeTitle(c))
		},
		{
			key: 'status',
			header: m.common_status(),
			width: 160,
			minWidth: 170,
			type: 'custom',
			render: pill
		},
		{ key: 'source', header: m.changes_pipeline(), width: 130, value: (c) => visible(c.source) },
		{
			key: 'run_as',
			header: m.changes_asked_by(),
			width: 150,
			value: asker
		},
		{
			key: 'risk',
			header: m.changes_risk(),
			width: 170,
			minWidth: 160,
			type: 'custom',
			render: (c) => wrapped(c.risk >= 3 ? worst(c) : '')
		},
		{
			key: 'proposed_at',
			header: m.changes_col_asked(),
			width: 170,
			value: (c) => formatRelativeTime(c.proposed_at)
		}
	];

	// On a phone each change is one cell, with how it went, who asked and when under its name, so none of them is off the side of the table
	const phone = new Room(640);
	const stacked: DataTableColumn<Change>[] = [
		{
			key: 'summary',
			header: m.changes_col_change(),
			minWidth: 200,
			type: 'custom',
			render: (c) =>
				html`<span
					style="display:flex;flex-direction:column;align-items:flex-start;gap:var(--space-1);min-inline-size:0;max-inline-size:100%"
					><a
						class="mm-link"
						href=${href(c)}
						style="max-inline-size:100%;overflow:hidden;text-overflow:ellipsis;white-space:nowrap"
						>${changeTitle(c)}</a
					><span style="display:flex;align-items:center;gap:var(--space-2);max-inline-size:100%"
						>${pill(c)}<mm-text
							variant="caption"
							tone="secondary"
							style="flex:1;min-inline-size:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap"
							>${asker(c)} · ${formatRelativeTime(c.proposed_at)}</mm-text
						></span
					>${c.risk >= 3 ? html`<mm-text variant="caption" tone="secondary">${worst(c)}</mm-text>` : ''}</span
				>`
		}
	];

	function keepInUrl() {
		const url = new URL(page.url.href);
		for (const [key, value] of [
			['status', status],
			['pipeline', pipeline],
			['search', search],
			['page', pageNumber > 1 ? String(pageNumber) : '']
		]) {
			if (value) url.searchParams.set(key, value);
			else url.searchParams.delete(key);
		}
		// eslint-disable-next-line svelte/no-navigation-without-resolve -- the page's own address with its filters
		replaceState(url, page.state);
	}

	let turn = 0;
	async function load(quiet = false) {
		const mine = ++turn;
		if (!quiet) loading = true;
		try {
			const [all, first, open] = await Promise.all([
				listChanges({
					status,
					pipeline,
					search,
					limit: PAGE_SIZE,
					offset: (pageNumber - 1) * PAGE_SIZE
				}),
				listChanges({ waiting: true, limit: WAITING_SHOWN }),
				listChanges({ follow_up: true, limit: WAITING_SHOWN })
			]);
			if (mine !== turn) return;
			rows = all.actions;
			total = all.total;
			waiting = first.actions;
			waitingTotal = first.total;
			toFollowUp = open.actions;
			waitingChanges.set(waitingTotal);
			error = '';
			forbidden = false;
		} catch (e) {
			if (mine !== turn || quiet) return;
			forbidden = e instanceof ChangeError && e.status === 403;
			error = e instanceof Error ? e.message : m.changes_error_failed();
		} finally {
			if (mine === turn) loading = false;
		}
	}

	function filter() {
		pageNumber = 1;
		keepInUrl();
		void load();
	}

	/** Stops every agent and every change through a plugin, or lets them go on. One press each way, so neither asks whether it was meant. */
	async function stop(paused: boolean) {
		if (stopping) return;
		stopping = true;
		try {
			settings = await setChangesPaused(paused, '');
			// The button they pressed is gone, and the other one takes it back, so a second press must not land there
			head?.focus();
			void load(true);
			// Plugins take a few seconds to be there again, and only then can anything be approved
			if (!paused) for (const s of [3, 6, 12]) setTimeout(() => !gone && load(true), s * 1000);
		} catch (e) {
			toasts.error(e instanceof Error ? e.message : m.changes_error_failed());
		} finally {
			stopping = false;
		}
	}

	/** What had to be done after a change that went round what manages its target is done. */
	async function close(c: Change) {
		if (closing || !place.still()) return;
		closing = c.id;
		try {
			await closeFollowUp(c.id);
			toFollowUp = toFollowUp.filter((x) => x.id !== c.id);
			place.moved();
			head?.focus();
		} catch (e) {
			toasts.error(e instanceof Error ? e.message : m.changes_error_failed());
		} finally {
			closing = '';
		}
	}

	let searchTimer: ReturnType<typeof setTimeout>;
	function onSearch(value: string) {
		search = value;
		clearTimeout(searchTimer);
		searchTimer = setTimeout(filter, 300);
	}

	function loadSettings() {
		if (!auth.hasPermission('tool', 'manage')) return;
		getChangeSettings().then(
			(s) => (settings = s),
			() => {}
		);
	}

	onAccessChange(() => {
		void load(!forbidden);
		loadSettings();
	});
	onMount(() => {
		void load();
		// Only for the filter, and someone who may not see pipelines goes without it
		listPipelineTools().then(
			(r) => (pipelines = r.pipelines.map((p) => ({ id: p.pipeline_id, name: p.pipeline }))),
			() => {}
		);
		loadSettings();
		const timer = setInterval(() => {
			if (!document.hidden) void load(true);
		}, REFRESH_MS);
		return () => {
			gone = true;
			clearInterval(timer);
			clearTimeout(searchTimer);
		};
	});
</script>

<div class="mm-stack">
	<mm-page-header heading={m.changes_title()} tabindex="-1" bind:this={head}>
		{#if settings?.available && !settings.paused}
			<mm-button
				slot="actions"
				variant="secondary"
				icon="pause"
				loading={stopping}
				onclick={() => stop(true)}
			>
				{m.changes_pause()}
			</mm-button>
		{/if}
	</mm-page-header>

	{#if forbidden}
		<NoAccess thing={m.changes_thing()} />
	{:else}
		{#if settings?.paused}
			<mm-callout tone="warning" heading={m.changes_paused_heading()}>
				{#if settings.reason}{visible(settings.reason)} ·{/if}
				{m.changes_paused_by({
					name: visible(settings.updated_by_name || actorName(settings.updated_by)),
					when: formatStamp(settings.updated_at)
				})}
				<mm-button
					slot="actions"
					size="sm"
					variant="primary"
					icon="play-arrow"
					loading={stopping}
					onclick={() => stop(false)}
				>
					{m.changes_resume()}
				</mm-button>
			</mm-callout>
		{:else if rows.some(isStopped)}
			<mm-callout tone="warning" heading={m.changes_paused_heading()}>
				{m.changes_stopped_all()}
			</mm-callout>
		{/if}

		{#if !filtered}
			<WaitingChanges
				items={byUrgency(waiting.map(changeItem))}
				total={waitingTotal}
				ondecided={() => load(true)}
			/>
			{#if toFollowUp.length}
				<mm-panel heading={m.changes_follow_up()} padding="none">
					<mm-list aria-label={m.changes_follow_up()}>
						{#each toFollowUp as c (c.id)}
							{@const why = c.approvals.find((a) => a.reason)?.reason}
							<mm-list-item
								secondary={[m.changes_follow_up_do(), why && visible(why)]
									.filter(Boolean)
									.join(' · ')}
							>
								<mm-link href={href(c)}>{changeTitle(c)}</mm-link>
								{#if c.can.follow_up?.allowed}
									<mm-button
										slot="end"
										size="sm"
										variant="secondary"
										loading={closing === c.id}
										disabled={!!closing}
										onclick={() => close(c)}
									>
										{m.common_close()}
									</mm-button>
								{/if}
							</mm-list-item>
						{/each}
					</mm-list>
				</mm-panel>
			{/if}
			<StandingRules />
		{/if}

		{#if !loading && !error && total === 0 && !filtered}
			<mm-empty-state heading={m.changes_empty_heading()} description={m.changes_empty_body()}>
				<mm-button slot="action" variant="secondary" href={resolve('/runs')}>
					{m.changes_open_plugins()}
				</mm-button>
			</mm-empty-state>
		{:else if !onlyMine}
			<mm-section heading={mine.length ? m.changes_rest() : m.changes_all()}>
				<div class="mm-stack" style="--mm-gap: var(--space-3)">
					<mm-toolbar label={m.changes_filters()}>
						<mm-search-field
							label={m.changes_search()}
							hide-label
							placeholder={m.changes_search()}
							shortcut="/"
							value={search}
							style="inline-size: min(18rem, 100%)"
							oninput={(e: Event) => onSearch((e.currentTarget as HTMLInputElement).value)}
						></mm-search-field>
						<mm-select
							label={m.common_status()}
							hide-label
							value={status || 'all'}
							style="inline-size: 13rem"
							onmm-change={(e: CustomEvent<{ value: string }>) => {
								status = e.detail.value === 'all' ? '' : e.detail.value;
								filter();
							}}
						>
							<mm-option value="all">{m.changes_filter_all()}</mm-option>
							{#each STATUSES as s (s.value)}
								<mm-option value={s.value}>{s.label()}</mm-option>
							{/each}
						</mm-select>
						{#if pipelines.length > 1 || (pipeline && pipelines.length)}
							<mm-select
								label={m.changes_pipeline()}
								hide-label
								value={pipeline || 'all'}
								style="inline-size: 13rem"
								onmm-change={(e: CustomEvent<{ value: string }>) => {
									pipeline = e.detail.value === 'all' ? '' : e.detail.value;
									filter();
								}}
							>
								<mm-option value="all">{m.changes_filter_all_pipelines()}</mm-option>
								{#each pipelines as p (p.id)}
									<mm-option value={p.id}>{p.name}</mm-option>
								{/each}
							</mm-select>
						{/if}
					</mm-toolbar>
					<mm-data-table
						label={mine.length ? m.changes_rest() : m.changes_all()}
						row-key="id"
						columns={phone.current ? stacked : columns}
						style:--mm-row={phone.current ? '92px' : '56px'}
						rows={rest}
						{loading}
						{error}
						empty-heading={m.changes_none_match()}
						empty-text={m.changes_none_match_body()}
						onmm-retry={() => load()}
					></mm-data-table>
					{#if total > PAGE_SIZE}
						<mm-pagination
							page={pageNumber}
							page-size={PAGE_SIZE}
							{total}
							page-sizes=""
							label={m.changes_pages()}
							onmm-page-change={(e: CustomEvent<{ page: number }>) => {
								pageNumber = e.detail.page;
								keepInUrl();
								void load();
							}}
						></mm-pagination>
					{/if}
				</div>
			</mm-section>
		{/if}
	{/if}
</div>
