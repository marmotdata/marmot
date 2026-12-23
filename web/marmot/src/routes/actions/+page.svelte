<script lang="ts">
	import { onMount } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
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
		getChangeSettings,
		listChanges,
		listPipelineTools,
		type Change,
		type ChangeSettings
	} from '#lib/changes/api.ts';
	import {
		askerName,
		changeTitle,
		phaseOf,
		pillOf,
		riskWords,
		until,
		visible
	} from '#lib/changes/view.ts';
	import { waitingChanges } from '#lib/changes/waiting.ts';
	import { auth } from '#lib/stores/auth.ts';
	import { formatRelativeTime } from '#lib/utils/format.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';

	// Every change someone or something asked for through a plugin's tool: the ones waiting for whoever is looking first, then all of them with the filters the API has
	setCrumbs([{ label: m.changes_title() }]);

	const PAGE_SIZE = 25;
	const WAITING_SHOWN = 10;
	const WAITING_REST = 100;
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
	let rows = $state<Change[]>([]);
	let total = $state(0);
	let loading = $state(true);
	let error = $state('');
	let forbidden = $state(false);
	let pipelines = $state<{ id: string; name: string }[]>([]);
	let settings = $state<ChangeSettings | null>(null);

	let filtered = $derived(!!(status || pipeline || search));
	// A change is on the page once: what waits for the viewer stands on its own and is left out below, until they look for something, and then what they look for is all there is
	let ready = $derived(waiting.filter((c) => phaseOf(c) === 'yours'));
	let mine = $derived(filtered ? [] : ready.slice(0, WAITING_SHOWN));
	let mineTotal = $derived(waitingTotal - (waiting.length - ready.length));
	let rest = $derived(rows.filter((r) => !mine.some((w) => w.id === r.id)));
	let onlyMine = $derived(
		!filtered && !loading && !error && total > 0 && total <= PAGE_SIZE && !rest.length
	);

	const href = (c: Change) => resolve('/actions/[id]', { id: c.id });
	// Undoing an agent's change is a person's own request
	const asker = (c: Change) => (!c.undo_of && c.task_name ? visible(c.task_name) : askerName(c));
	const about = (c: Change) =>
		`${m.changes_row_about({ name: asker(c), pipeline: visible(c.source) })} · ${riskWords(c.risk)}`;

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
			width: 340,
			minWidth: 200,
			type: 'custom',
			href,
			render: (c) => wrapped(changeTitle(c))
		},
		{
			key: 'status',
			header: m.common_status(),
			width: 170,
			minWidth: 170,
			type: 'custom',
			render: pill
		},
		{ key: 'source', header: m.changes_pipeline(), width: 150, value: (c) => visible(c.source) },
		{
			key: 'run_as',
			header: m.changes_asked_by(),
			width: 150,
			value: asker
		},
		{
			key: 'risk',
			header: m.changes_risk(),
			width: 190,
			minWidth: 160,
			type: 'custom',
			render: (c) => wrapped(riskWords(c.risk))
		},
		{
			key: 'proposed_at',
			header: m.changes_col_asked(),
			width: 130,
			value: (c) => formatRelativeTime(c.proposed_at)
		}
	];

	// On a phone each change is one cell, with how it went, who asked and when under its name, so none of them is off the side of the table
	const phone = new MediaQuery('max-width: 40rem', false);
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
					><mm-text variant="caption" tone="secondary">${riskWords(c.risk)}</mm-text></span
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

	// The API counts a change on hold as waiting too, so where newer ones on hold leave too few that can be approved now, the older ones are asked for as well
	async function waitingForViewer() {
		const first = await listChanges({ waiting: true, limit: WAITING_SHOWN });
		const short = first.actions.some((c) => phaseOf(c) !== 'yours');
		if (!short || first.total <= first.actions.length) return first;
		const older = await listChanges({
			waiting: true,
			limit: WAITING_REST,
			offset: WAITING_SHOWN
		});
		return { ...first, actions: [...first.actions, ...older.actions] };
	}

	let turn = 0;
	async function load(quiet = false) {
		const mine = ++turn;
		if (!quiet) loading = true;
		try {
			const [all, first] = await Promise.all([
				listChanges({
					status,
					pipeline,
					search,
					limit: PAGE_SIZE,
					offset: (pageNumber - 1) * PAGE_SIZE
				}),
				waitingForViewer()
			]);
			if (mine !== turn) return;
			rows = all.actions;
			total = all.total;
			waiting = first.actions;
			waitingTotal = first.total;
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

	let searchTimer: ReturnType<typeof setTimeout>;
	function onSearch(value: string) {
		search = value;
		clearTimeout(searchTimer);
		searchTimer = setTimeout(filter, 300);
	}

	onMount(() => {
		void load();
		// Only for the filter, and someone who may not see pipelines goes without it
		listPipelineTools().then(
			(r) => (pipelines = r.pipelines.map((p) => ({ id: p.pipeline_id, name: p.pipeline }))),
			() => {}
		);
		if (auth.hasPermission('tool', 'manage')) {
			getChangeSettings().then(
				(s) => (settings = s),
				() => {}
			);
		}
		const timer = setInterval(() => {
			if (!document.hidden) void load(true);
		}, REFRESH_MS);
		return () => {
			clearInterval(timer);
			clearTimeout(searchTimer);
		};
	});
</script>

<div class="mm-stack">
	<mm-page-header heading={m.changes_title()} description={m.changes_description()}
	></mm-page-header>

	{#if forbidden}
		<NoAccess thing={m.changes_thing()} />
	{:else}
		{#if settings?.paused}
			<mm-callout tone="warning" heading={m.changes_paused_heading()}>
				{visible(settings.reason)}
				<mm-button
					slot="actions"
					size="sm"
					variant="secondary"
					href={resolve('/settings/plugins?tab=tools')}
				>
					{m.changes_open_tool_settings()}
				</mm-button>
			</mm-callout>
		{/if}

		{#if mine.length}
			<mm-panel heading={m.changes_state_yours()} count={mineTotal} padding="none">
				<mm-list aria-label={m.changes_state_yours()}>
					{#each mine as c (c.id)}
						<mm-list-item href={href(c)} secondary={about(c)}>
							{changeTitle(c)}
							<mm-text slot="end" variant="dense" tone="secondary">
								{m.changes_expires_when({ when: until(c.expires_at) })}
							</mm-text>
						</mm-list-item>
					{/each}
				</mm-list>
				{#if mineTotal > mine.length}
					<mm-text variant="dense" tone="secondary" block class="more">
						{m.changes_waiting_more({ count: mineTotal - mine.length })}
					</mm-text>
				{/if}
			</mm-panel>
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

<style>
	.more {
		padding: var(--space-3) var(--space-4);
	}
</style>
