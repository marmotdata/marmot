<script lang="ts">
	import '@marmotdata/elements/filter-pill.js';
	import '@marmotdata/elements/toolbar.js';
	import { onDestroy, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import type { MmPageChangeDetail } from '@marmotdata/elements/classes/pagination.js';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import {
		getAgentCapabilities,
		getAgentOverview,
		isAgentsNotEnabled,
		listAgents,
		listObservedAgents
	} from '#lib/agents/api.ts';
	import type { Asset } from '#lib/assets/types.ts';
	import { loadModels, modelGap, noModels } from '#lib/agents/models.ts';
	import { isActive } from '#lib/agents/format.ts';
	import {
		isFiltered,
		parseAgentsQuery,
		agentsQueryString,
		showsObserved,
		type AgentsKind,
		type AgentsListQuery,
		type AgentsScope
	} from '#lib/agents/listQuery.ts';
	import type {
		Agent,
		AgentCapabilities,
		AgentList as AgentListPage,
		AgentOverview,
		AgentStateFilter
	} from '#lib/agents/api.ts';
	import AgentCreateFlow from '#components/agents/AgentCreateFlow.svelte';
	import AgentList from '#components/agents/AgentList.svelte';
	import AgentNeedsYou, {
		byUrgency,
		agentItem,
		waitingItem
	} from '#components/agents/AgentNeedsYou.svelte';
	import AgentStarters from '#components/agents/AgentStarters.svelte';
	import NoModel from '#components/agents/NoModel.svelte';
	import AgentsUnavailable from '#components/agents/AgentsUnavailable.svelte';

	// Agents: what needs the viewer first, then one row per agent with what it last found and when it runs next, then the agents that run elsewhere and report to Marmot, all in one list. Before there are any agents the page is where one is made.
	const PAGE_SIZE = 25;
	const NEEDS_SHOWN = 3;
	// Below this many agents the page still suggests a couple of ready-made ones
	const FEW_AGENTS = 5;
	const STARTERS_SHOWN = 2;
	const POLL_MS = 5000;

	let canView = $derived(holdsAtRoot($myAccess, 'tasks:view'));
	let canManage = $derived(holdsAtRoot($myAccess, 'tasks:manage'));

	let q = $derived(parseAgentsQuery(page.url.searchParams));
	let key = $derived(agentsQueryString(q));
	let filtered = $derived(isFiltered(q));

	let capabilities = $state<AgentCapabilities | null>(null);
	let enabled = $state<boolean | null>(null);
	let list = $state<AgentListPage | null>(null);
	let observed = $state<Asset[]>([]);
	let models = $state(noModels);
	let attention = $state<Agent[]>([]);
	let attentionTotal = $state(0);
	let overview = $state<AgentOverview | null>(null);
	// Whether the instance has any agent the viewer may see; until it has, the page is where one is made
	let anyAgent = $state(true);
	let loading = $state(true);
	let error = $state('');
	let search = $state('');
	// Cancelling the first agent starts the composer afresh, since Cancel would go to this same page
	let flowKey = $state(0);
	let pushedSearch: string | undefined;
	let searchTimer: ReturnType<typeof setTimeout> | undefined;
	let pollTimer: ReturnType<typeof setTimeout> | undefined;
	// Counts the requests so an answer that arrives after a newer one is dropped
	let latest = 0;

	setCrumbs([{ label: m.agents_heading() }]);

	let agents = $derived(list?.agents ?? []);
	let ownTotal = $derived(list?.total ?? 0);
	// Observed agents follow Marmot's own, so they fill what the server's page leaves and every page after it
	let start = $derived((q.page - 1) * PAGE_SIZE);
	let observedShown = $derived(
		observed.slice(Math.max(0, start - ownTotal), Math.max(0, start + PAGE_SIZE - ownTotal))
	);
	let total = $derived(ownTotal + observed.length);
	let gap = $derived(modelGap(models, capabilities?.reason));
	let waiting = $derived(overview?.waiting ?? []);
	let firstUse = $derived(!loading && !error && !anyAgent && !filtered);
	let needs = $derived(
		byUrgency([...waiting.map(waitingItem), ...attention.map(agentItem)]).slice(0, NEEDS_SHOWN)
	);
	let needsTotal = $derived(waiting.length + attentionTotal);
	let steps = $derived(
		Object.fromEntries(
			(overview?.running ?? []).flatMap((r) => (r.step ? [[r.task_id, r.step]] : []))
		)
	);
	let pills = $derived<{ state: AgentStateFilter; label: string; count: number }[]>([
		{ state: 'attention', label: m.agents_pill_attention(), count: list?.attention ?? 0 },
		{ state: 'running', label: m.agents_outcome_running(), count: list?.running ?? 0 },
		{ state: 'paused', label: m.agents_paused(), count: list?.paused ?? 0 }
	]);
	let kinds = $derived<{ kind: AgentsKind; label: string }[]>([
		{ kind: 'marmot', label: m.agents_badge_marmot() },
		{ kind: 'observed', label: m.agents_badge_observed() }
	]);
	let fewAgents = $derived(!filtered && q.page === 1 && ownTotal < FEW_AGENTS);

	function go(patch: Partial<AgentsListQuery>, replace = false) {
		const qs = agentsQueryString({ ...q, page: 1, ...patch });
		goto(qs ? resolve(`/agents?${qs}`) : resolve('/agents'), { replace, reset: false });
	}

	// A quiet load keeps what is shown while the request is out, so polling never flickers
	async function load(query: AgentsListQuery, quiet = false) {
		const request = ++latest;
		clearTimeout(pollTimer);
		if (!quiet) loading = true;
		error = '';
		try {
			if (enabled === null) {
				capabilities = await getAgentCapabilities();
				// Without a model there is still a list to show, with what to do about it
				enabled = capabilities.enabled || capabilities.reason === 'no_model';
				loadModels().then((found) => (models = found));
				if (!enabled) return;
			}
			const searchText = query.search.trim();
			const own = query.kind !== 'observed';
			const [page, mine, now, elsewhere] = await Promise.all([
				listAgents({
					mine: query.scope === 'mine',
					search: searchText || undefined,
					state: query.state || undefined,
					sort: 'attention',
					limit: own ? PAGE_SIZE : 1,
					offset: own ? (query.page - 1) * PAGE_SIZE : 0
				}),
				listAgents({ mine: true, state: 'attention', sort: 'recent', limit: NEEDS_SHOWN }),
				getAgentOverview(),
				showsObserved(query) ? listObservedAgents(searchText) : Promise.resolve([])
			]);
			// An empty list of one's own agents may still leave other people's to show
			const any =
				page.total > 0 || mine.total > 0 || elsewhere.length > 0 || isFiltered(query)
					? true
					: query.scope === 'mine';
			if (request !== latest) return;
			list = own ? page : { ...page, agents: [], total: 0 };
			observed = elsewhere;
			attention = mine.agents;
			attentionTotal = mine.total;
			overview = now;
			anyAgent = any || now.waiting.length > 0;
			// While anything is running, look again until it has an answer
			const active =
				now.running.length > 0 || page.agents.some((t) => isActive(t.last_run?.status));
			if (active) pollTimer = setTimeout(() => load(query, true), POLL_MS);
		} catch (err) {
			if (isAgentsNotEnabled(err)) enabled = false;
			else if (request === latest && !quiet) {
				error = err instanceof Error ? err.message : m.agents_error_list();
			}
		} finally {
			if (request === latest) loading = false;
		}
	}

	// Each change of search, filter or page loads once; what load reads along the way does not
	$effect(() => {
		void key;
		untrack(() => load(q));
	});

	// The search box follows the URL when it changes from outside, such as Back, but not the echo of its own typing
	$effect(() => {
		const value = q.search;
		untrack(() => {
			if (value !== pushedSearch) search = value;
			pushedSearch = value;
		});
	});

	function onSearch(value: string) {
		search = value;
		clearTimeout(searchTimer);
		searchTimer = setTimeout(() => {
			pushedSearch = value.trim();
			go({ search: value }, true);
		}, 250);
	}

	function clearFilters() {
		search = '';
		pushedSearch = '';
		go({ search: '', state: '', kind: '' });
	}

	onDestroy(() => {
		clearTimeout(searchTimer);
		clearTimeout(pollTimer);
	});
</script>

<svelte:head>
	<title>{m.agents_page_title()}</title>
</svelte:head>

<div class="mm-stack" style="--mm-gap: var(--space-6)">
	{#if firstUse}
		<mm-page-header heading={m.agents_heading()} description={m.agents_first_lede()}
		></mm-page-header>
	{:else}
		<mm-page-header heading={m.agents_heading()}>
			{#if canManage && enabled && gap !== 'none'}
				<mm-button slot="actions" variant="primary" icon="add" href={resolve('/agents/new')}>
					{m.agents_create_button()}
				</mm-button>
			{/if}
		</mm-page-header>
	{/if}

	{#if $myAccess.checked && !canView}
		<AgentsUnavailable reason="no-access" />
	{:else if enabled === false}
		<AgentsUnavailable reason="not-enabled" />
	{:else if error}
		<mm-callout tone="danger" heading={m.agents_error_list()}>
			{error}
			<mm-button slot="actions" size="sm" icon="refresh" onclick={() => load(q)}>
				{m.common_retry()}
			</mm-button>
		</mm-callout>
	{:else if firstUse}
		<!-- With nothing to list, the page is New agent: the composer and the ready-made agents -->
		{#if canManage && gap === 'none'}
			<NoModel {gap} />
		{:else if canManage && capabilities}
			{#key flowKey}
				<AgentCreateFlow
					{capabilities}
					cancelHref={resolve('/agents')}
					oncancel={() => flowKey++}
				/>
			{/key}
		{:else}
			<mm-empty-state
				heading={m.agents_empty_heading()}
				description={m.agents_empty_description_view()}
				seed={6}
			></mm-empty-state>
		{/if}
	{:else if loading && !list}
		<mm-skeleton loading count={6}></mm-skeleton>
	{:else}
		{#if gap}
			<NoModel {gap} callout />
		{/if}

		{#if needs.length}
			<AgentNeedsYou
				items={needs}
				total={needsTotal}
				onseeall={() => go({ scope: 'mine', state: 'attention', search: '', kind: '' })}
			/>
		{/if}

		<mm-section level={2}>
			<span slot="heading" class="mm-cluster">
				{q.scope === 'mine' ? m.agents_scope_mine() : m.agents_scope_all()}<mm-count value={total}
				></mm-count>
			</span>
			<div class="mm-stack" style="--mm-gap: var(--space-3)">
				<mm-toolbar label={m.agents_filter_label()}>
					<mm-search-field
						label={m.agents_search_agents()}
						hide-label
						placeholder={m.agents_search_agents()}
						shortcut="/"
						value={search}
						style="inline-size: min(20rem, 100%)"
						onmm-input={(e: CustomEvent<MmValueDetail>) => onSearch(e.detail.value)}
					></mm-search-field>
					<mm-select
						label={m.agents_scope_label()}
						hide-label
						value={q.scope}
						style="inline-size: 12rem"
						onmm-change={(e: CustomEvent<{ value: string }>) =>
							go({ scope: e.detail.value as AgentsScope })}
					>
						<mm-option value="all">{m.agents_scope_all()}</mm-option>
						<mm-option value="mine">{m.agents_scope_mine()}</mm-option>
					</mm-select>
					{#each kinds as k (k.kind)}
						<mm-filter-pill
							pressed={q.kind === k.kind}
							onmm-change={(e: CustomEvent<{ pressed: boolean }>) =>
								go({ kind: e.detail.pressed ? k.kind : '' })}
						>
							{k.label}
						</mm-filter-pill>
					{/each}
					{#each pills as pill (pill.state)}
						{#if pill.count > 0 || q.state === pill.state}
							<mm-filter-pill
								pressed={q.state === pill.state}
								count={pill.count}
								onmm-change={(e: CustomEvent<{ pressed: boolean }>) =>
									go({ state: e.detail.pressed ? pill.state : '' })}
							>
								{pill.label}
							</mm-filter-pill>
						{/if}
					{/each}
				</mm-toolbar>

				{#if agents.length === 0 && observedShown.length === 0}
					{#if filtered}
						<mm-empty-state
							compact
							heading={m.agents_no_match()}
							description={m.agents_no_match_body()}
						>
							<mm-button slot="action" variant="secondary" onclick={clearFilters}>
								{m.agents_clear_filters()}
							</mm-button>
						</mm-empty-state>
					{:else}
						<mm-empty-state
							compact
							heading={m.agents_none_yours_heading()}
							description={m.agents_none_yours_body()}
						></mm-empty-state>
					{/if}
				{:else}
					<AgentList {agents} observed={observedShown} {steps} label={m.agents_table_label()} />
				{/if}

				{#if total > PAGE_SIZE}
					<mm-pagination
						label={m.agents_pagination_label()}
						page={q.page}
						page-size={PAGE_SIZE}
						page-sizes=""
						{total}
						onmm-page-change={(e: CustomEvent<MmPageChangeDetail>) => go({ page: e.detail.page })}
					></mm-pagination>
				{/if}
			</div>
		</mm-section>

		{#if fewAgents && canManage && capabilities && !gap}
			<AgentStarters canAct={!!capabilities.actions} count={STARTERS_SHOWN} />
		{/if}
	{/if}
</div>
