<script lang="ts">
	import { greetingName } from '#lib/home/greeting.ts';
	import { onMount, tick } from 'svelte';
	import { resolve } from '$app/paths';
	import { setCrumbs } from '#lib/mm/index.ts';
	import ConnectDrawer, { type ConnectTab } from '#components/home/ConnectDrawer.svelte';
	import SetupSteps from '#components/home/SetupSteps.svelte';
	import AskLater from '#components/home/AskLater.svelte';
	import AskMarmot from '#components/assistant/AskMarmot.svelte';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import NeedsYou from '#components/home/NeedsYou.svelte';
	import HomeLand from '#components/home/HomeLand.svelte';
	import type { AskAsset } from '#lib/assistant/suggest.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';
	import { fetchApi } from '#lib/api.ts';
	import { kindOfType, knowledgeKinds } from '#lib/knowledge/kinds.ts';
	import { holdsAtRoot, myAccess, onAccessChange } from '#lib/iam/myAccess.ts';
	import { auth } from '#lib/stores/auth.ts';
	import { userProfile } from '#lib/stores/user.ts';
	import { setupBegun, setupOver } from '#lib/stores/setup.svelte.ts';
	import { nextStep, sourceState, type SetupStep } from '#lib/home/setup.ts';
	import { isNoModelReason } from '#lib/assistant/api.ts';
	import { listSuggestions, nameOf, type SourceSuggestion } from '#lib/connect/suggestions.ts';
	import { listObservedAgents } from '#lib/agents/api.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { assetRouteParamsFor } from '#lib/mrn.ts';
	import { formatNumber, formatRelativeTime } from '#lib/utils/format.ts';
	import { listQueryHistory } from '#lib/dataquery/api.ts';
	import { assetRouteParams } from '#lib/dataquery/format.ts';
	import { listRecent, listStaleAssets, type RecentItem, type StaleAsset } from '#lib/home/api.ts';
	import { listSavedQueries, savedQueryHref, type SavedQuery } from '#lib/savedqueries/api.ts';

	interface AssetSummary {
		types: Record<string, { count?: number }>;
		providers: Record<string, number>;
	}

	interface MyAsset {
		id: string;
		name: string;
		type: string;
		providers?: string[];
		mrn?: string;
	}

	interface ViewedAsset {
		asset_id: string;
		asset_name: string;
		asset_type: string;
		asset_provider: string;
		count: number;
	}

	type RunState = 'pending' | 'claimed' | 'running' | 'succeeded' | 'failed' | 'cancelled';

	interface PipelineRun {
		id: string;
		schedule_id?: string;
		pipeline_name?: string;
		status: RunState;
		started_at?: string;
		finished_at?: string;
		created_at: string;
	}

	interface Pipeline {
		id: string;
		name: string;
		plugin_id: string;
		last_run_status?: string;
		created_by?: string;
		managed_by?: string;
	}

	setCrumbs([{ label: m.nav_home() }]);

	const canQuery = $derived(auth.hasPermission('assets', 'query'));
	const canManageIngestion = $derived(auth.hasPermission('ingestion', 'manage'));
	const canViewIngestion = $derived(canManageIngestion || auth.hasPermission('ingestion', 'view'));
	const canManageModels = $derived(holdsAtRoot($myAccess, 'models:manage'));

	let loading = $state(true);
	let unreachable = $state(false);
	let noAccess = $state(false);
	let summary = $state<AssetSummary>({ types: {}, providers: {} });
	let myAssets = $state<MyAsset[]>([]);
	let viewed = $state<ViewedAsset[]>([]);
	let clientSeen = $state(false);
	let pipelines = $state<Pipeline[]>([]);
	let runs = $state<PipelineRun[]>([]);
	let recents = $state<RecentItem[]>([]);
	let savedQueries = $state<SavedQuery[]>([]);
	let found = $state<{ first: string; total: number } | null>(null);
	let foundHealth = $state.raw<SourceSuggestion>();
	let stale = $state<StaleAsset[]>([]);
	let staleTotal = $state(0);

	let connect = $state<ConnectTab | null>(null);

	// Agent assets are cataloged from agents themselves, so they do not count as a connected source
	let sourceAssets = $derived(
		Object.entries(summary.types).reduce(
			(n, [type, t]) => (type === 'Agent' ? n : n + (t.count ?? 0)),
			0
		)
	);

	let source = $derived(sourceState(pipelines, summary));
	let done = $derived<Record<SetupStep, boolean>>({
		source: source === 'connected',
		model: assistant.ready,
		agent: clientSeen
	});
	// Only what this person may do is asked of them, and a model only where Marmot could be asked at all
	let steps = $derived<SetupStep[]>([
		...(canManageIngestion ? (['source'] as const) : []),
		...(canManageModels && (assistant.ready || isNoModelReason(assistant.availability))
			? (['model'] as const)
			: []),
		'agent'
	]);
	const maySetUp = $derived(canManageIngestion || canManageModels);
	let settingUp = $derived(
		!loading && !unreachable && !noAccess && maySetUp && setupBegun.value && !setupOver.value
	);
	// The box waits for the first load only in a browser that may have to set Marmot up first
	let asks = $derived(!settingUp && (!loading || !maySetUp || setupOver.value));
	let failedSource = $derived(
		source === 'failed' ? (pipelines.find((p) => p.last_run_status === 'failed') ?? null) : null
	);
	let blank = $derived(sourceAssets === 0);

	interface JumpItem {
		key: string;
		name: string;
		caption: string;
		href: string;
		provider?: string;
		icon?: string;
	}

	const KIND_ICONS: Record<string, string> = {
		glossary_term: 'menu-book',
		data_product: 'package-2',
		saved_query: 'terminal'
	};

	// An asset's mark in a list: a knowledge entry's kind icon, since every entry has Marmot as its provider, otherwise the provider's logo.
	function assetMark(
		type: string | undefined,
		provider: string | undefined
	): { provider?: string; icon?: string } {
		const kind = kindOfType(type, $knowledgeKinds);
		if (kind) return { icon: kind.icon };
		return { provider: provider?.toLowerCase() || undefined };
	}

	function kindLabel(r: RecentItem): string {
		if (r.kind === 'glossary_term') return m.home_jump_kind_term();
		if (r.kind === 'data_product') return m.home_jump_kind_product();
		if (r.kind === 'saved_query') return m.home_jump_kind_saved();
		return r.type || m.home_jump_kind_asset();
	}

	// Relative times sit mid-caption, so "Just now" drops its capital there
	function ago(date: string): string {
		const text = formatRelativeTime(date);
		return text === m.common_just_now() ? text.toLocaleLowerCase() : text;
	}

	function recentHref(r: RecentItem): string {
		if (r.kind === 'glossary_term') return resolve('/glossary/[[id]]', { id: r.id });
		if (r.kind === 'data_product') return resolve('/products/[id]', { id: r.id });
		const route = r.mrn ? assetRouteParams(r.mrn) : null;
		return route ? resolve('/discover/[type]/[service]/[name]', route) : '';
	}

	// What the viewer opened or ran last, newest first; saved queries count from when they were last run, viewed or saved
	let recentItems = $derived.by<JumpItem[]>(() => {
		const viewedAt = new Map(
			recents.filter((r) => r.kind === 'saved_query').map((r) => [r.id, r.viewed_at])
		);
		const dated: { at: number; item: JumpItem }[] = recents
			.filter((r) => r.kind !== 'saved_query')
			.map((r) => ({
				at: new Date(r.viewed_at).getTime(),
				item: {
					key: `${r.kind}:${r.id}`,
					name: r.name,
					caption: m.home_jump_viewed({
						kind: kindLabel(r),
						when: ago(r.viewed_at)
					}),
					href: recentHref(r),
					icon: KIND_ICONS[r.kind] ?? 'table',
					...(r.kind === 'asset' ? assetMark(r.type, r.provider) : {})
				}
			}));
		for (const q of savedQueries) {
			const viewed = viewedAt.get(q.id);
			const ran = q.last_run_at ? new Date(q.last_run_at).getTime() : 0;
			const seen = viewed ? new Date(viewed).getTime() : 0;
			const at = Math.max(ran, seen, new Date(q.updated_at).getTime());
			let caption = m.home_jump_saved({ when: ago(q.updated_at) });
			if (ran && ran >= seen) caption = m.home_jump_ran({ when: ago(q.last_run_at!) });
			else if (seen)
				caption = m.home_jump_viewed({ kind: m.home_jump_kind_saved(), when: ago(viewed!) });
			dated.push({
				at,
				item: {
					key: `saved_query:${q.id}`,
					name: q.name,
					caption,
					href: savedQueryHref(resolve('/query'), q),
					icon: KIND_ICONS.saved_query
				}
			});
		}
		return dated
			.sort((a, b) => b.at - a.at)
			.slice(0, 5)
			.map((d) => d.item);
	});

	// Before the viewer has opened anything, owned assets then what people open most, so they still have somewhere to go back to
	let jumpItems = $derived.by<JumpItem[]>(() => {
		if (recentItems.length > 0) return recentItems;
		const owned = myAssets.map((a) => ({
			key: a.id,
			name: a.name,
			caption: a.type,
			...assetMark(a.type, a.providers?.[0]),
			href: resolve('/discover/[type]/[service]/[name]', myAssetParams(a))
		}));
		const popular = viewed
			.filter((v) => !myAssets.some((a) => a.id === v.asset_id))
			.map((v) => ({
				key: v.asset_id,
				name: v.asset_name,
				caption: v.asset_type,
				...assetMark(v.asset_type, v.asset_provider),
				href: resolve('/discover/[type]/[service]/[name]', {
					type: v.asset_type,
					service: v.asset_provider,
					name: v.asset_name
				})
			}));
		return [...owned, ...popular].slice(0, 5);
	});

	// What the questions under the ask box are about
	let askAssets = $derived.by<AskAsset[]>(() => {
		const opened = recents.filter((r) => r.kind === 'asset' && r.mrn);
		return [
			...opened.map((r) => ({
				name: r.name,
				mrn: r.mrn,
				type: '',
				providers: r.provider ? [r.provider] : []
			})),
			...myAssets.map((a) => ({
				name: a.name,
				mrn: a.mrn,
				type: a.type,
				providers: a.providers ?? []
			})),
			...viewed.map((v) => ({
				name: v.asset_name,
				mrn: undefined,
				type: v.asset_type,
				providers: v.asset_provider ? [v.asset_provider] : []
			}))
		].flatMap((a) => {
			const route = assetRouteParamsFor(a);
			const [type, service, name] = [route.type, route.service, route.name].map(decodeURIComponent);
			if (!type || !service || kindOfType(type, $knowledgeKinds)) return [];
			return {
				name: a.name,
				href: resolve('/discover/[type]/[service]/[name]', route),
				route: { type, service, name },
				provider: a.providers[0]?.toLowerCase()
			};
		});
	});

	/** Whether Marmot has a question for them beside the map, and nothing until that is known. */
	let toConfirm = $state<boolean>();

	// Somebody who may not see pipelines cannot tell a Marmot without any from one that shows them nothing
	let nothingThere = $derived.by(() => {
		if (loading || unreachable || noAccess || !blank || pipelines.length > 0) return '';
		if (canManageIngestion) return '';
		return canViewIngestion ? m.home_needs_nothing_connected_ask() : m.home_needs_nothing_to_see();
	});

	interface Attention {
		key: string;
		label: string;
		count?: number;
		secondary?: string;
		href: string;
		icon: string;
		provider?: string;
	}

	const STALE_SHOWN = 3;

	function staleDetail(a: StaleAsset): string {
		if (a.last_refreshed_at && a.pipeline_name)
			return m.home_attention_stale_detail({
				when: formatRelativeTime(a.last_refreshed_at),
				pipeline: a.pipeline_name
			});
		if (a.pipeline_name) return m.home_attention_stale_pipeline({ pipeline: a.pipeline_name });
		return '';
	}

	// Stale assets are named one by one so each links to its page; any beyond the first few are one row that opens the full list in Insights
	let staleAttention = $derived<Attention[]>([
		...stale.slice(0, STALE_SHOWN).map((a) => {
			const route = assetRouteParams(a.mrn);
			return {
				key: `stale:${a.id}`,
				label: m.home_attention_stale({ name: a.name }),
				secondary: staleDetail(a),
				href: route ? resolve('/discover/[type]/[service]/[name]', route) : '',
				icon: 'schedule',
				provider: a.providers?.[0]?.toLowerCase() || undefined
			};
		}),
		...(staleTotal > STALE_SHOWN
			? [
					{
						key: 'stale:more',
						label: m.home_attention_stale_more(),
						count: staleTotal - STALE_SHOWN,
						href: `${resolve('/insights')}?view=catalog`,
						icon: 'schedule'
					}
				]
			: [])
	]);
	let foundLine = $derived(
		!found
			? ''
			: found.total > 1
				? m.home_found_more({ name: found.first, count: formatNumber(found.total - 1) })
				: m.home_found({ name: found.first })
	);

	let attention = $derived<Attention[]>([
		...staleAttention,
		...(foundLine
			? [
					{
						key: 'found',
						label: foundLine,
						href: resolve('/pipelines/new'),
						icon: 'database'
					}
				]
			: [])
	]);

	/** The plugins whose tools tell Marmot what is wrong, once somebody switches them on. */
	const TELL_HEALTH = ['grafana', 'kubernetes'];
	/** Offered only for something the person has, by the name it has here, and nothing is said to those who have none. */
	let healthStep = $derived.by(() => {
		if (!canManageIngestion) return null;
		const reader = pipelines.find((p) => TELL_HEALTH.includes(p.plugin_id));
		if (reader)
			return {
				label: m.land_health_switch_on({ name: reader.name }),
				href: `${resolve('/runs/[id]', { id: reader.id })}?tab=tools`
			};
		return foundHealth
			? {
					label: m.land_health_connect({ name: nameOf(foundHealth) }),
					href: `${resolve('/pipelines/new')}?found=${encodeURIComponent(foundHealth.id)}`
				}
			: null;
	});

	// The run that failed most lately, within the week, unless its pipeline has run since. The runs come newest first
	let failedRun = $derived(
		runs.find(
			(r, i) =>
				r.status === 'failed' &&
				r.pipeline_name &&
				Date.now() - new Date(r.created_at).getTime() < 7 * 86_400_000 &&
				runs.findIndex((other) => other.pipeline_name === r.pipeline_name) === i
		)
	);

	let firstName = $derived(greetingName($userProfile));

	let greeting = $derived.by(() => {
		const hour = new Date().getHours();
		const part = hour < 12 ? 'morning' : hour < 18 ? 'afternoon' : 'evening';
		if (firstName) {
			if (part === 'morning') return m.home_greeting_morning({ name: firstName });
			if (part === 'afternoon') return m.home_greeting_afternoon({ name: firstName });
			return m.home_greeting_evening({ name: firstName });
		}
		if (part === 'morning') return m.home_greeting_morning_anonymous();
		if (part === 'afternoon') return m.home_greeting_afternoon_anonymous();
		return m.home_greeting_evening_anonymous();
	});

	function myAssetParams(a: MyAsset) {
		return assetRouteParamsFor(a);
	}

	async function json<T>(path: string, refused?: () => void): Promise<T | null> {
		try {
			const res = await fetchApi(path);
			if (res.status === 403) refused?.();
			return res.ok ? ((await res.json()) as T) : null;
		} catch {
			return null;
		}
	}

	async function loadFound() {
		if (!canManageIngestion || !auth.hasPermission('assets', 'view')) return;
		const { suggestions, total } = await listSuggestions().catch(() => ({
			suggestions: [],
			total: 0
		}));
		found = suggestions.length > 0 ? { first: nameOf(suggestions[0]), total } : null;
		foundHealth = suggestions.find((s) => TELL_HEALTH.includes(s.plugin_id));
	}

	/** An AI client counts once it has signed in, a query has come through MCP or the CLI, which is how coding agents reach Marmot, or an agent that runs elsewhere is in the catalog. Marmot's own agents and Ask Marmot are not clients. */
	async function lookForClient() {
		if (clientSeen || !maySetUp || setupOver.value) return;
		const [apps, queries, agents] = await Promise.all([
			json<{ apps?: { client_name?: string }[] }>('/users/me/connected-apps'),
			canQuery
				? listQueryHistory({ client: 'mcp,cli', limit: 1 }).catch(() => null)
				: Promise.resolve(null),
			summary.types['Agent']?.count ? listObservedAgents().catch(() => []) : Promise.resolve([])
		]);
		clientSeen =
			!!apps?.apps?.some((a) => a.client_name !== 'marmot-cli') ||
			!!queries?.total ||
			agents.length > 0;
	}

	/** Decides once in each browser whether there is anything to set up, so that nobody who has used Marmot for a while is asked. */
	function beginSetup() {
		if (setupBegun.value || setupOver.value || !maySetUp || noAccess || unreachable) return;
		if (assistant.availability === 'failed') return;
		if (
			nextStep(
				steps.filter((s) => s !== 'agent'),
				done,
				[]
			)
		)
			setupBegun.set(true);
		else setupOver.set(true);
	}

	async function endSetup() {
		setupOver.set(true);
		await tick();
		await tick();
		// They came to ask something
		document.querySelector<HTMLElement>('.hero mm-composer')?.focus();
	}

	async function load() {
		let refused = false;
		const now = new Date();
		const monthAgo = new Date(now.getTime() - 30 * 86_400_000);
		const [sum, mine, top, schedules, latestRuns, recentViews, saved, staleAssets] =
			await Promise.all([
				json<AssetSummary>('/assets/summary', () => (refused = true)),
				json<{ assets?: MyAsset[] }>('/assets/my-assets?limit=5'),
				json<ViewedAsset[] | { assets?: ViewedAsset[] }>(
					`/metrics/top-assets?start=${monthAgo.toISOString()}&end=${now.toISOString()}&limit=5`
				),
				json<{ schedules?: Pipeline[] }>('/ingestion/schedules?limit=5'),
				json<{ runs?: PipelineRun[] }>('/ingestion/runs?limit=100'),
				listRecent(10).catch(() => []),
				canQuery ? listSavedQueries(20).catch(() => null) : Promise.resolve(null),
				listStaleAssets(STALE_SHOWN).catch(() => null),
				loadFound(),
				// A model connected since, in Settings or in another tab, counts at once
				assistant.availability !== null && !assistant.ready
					? assistant.refresh()
					: assistant.check()
			]);
		// The asset summary backs every view, so without it Home shows nothing, and the API is taken to be unreachable unless it said no
		noAccess = refused;
		unreachable = sum === null && !refused;
		summary = { types: sum?.types ?? {}, providers: sum?.providers ?? {} };
		myAssets = mine?.assets ?? [];
		viewed = Array.isArray(top) ? top : (top?.assets ?? []);
		pipelines = schedules?.schedules ?? [];
		runs = latestRuns?.runs ?? [];
		recents = recentViews;
		savedQueries = saved?.queries ?? [];
		stale = staleAssets?.assets ?? [];
		staleTotal = staleAssets?.total ?? 0;
		await lookForClient();
		beginSetup();
		loading = false;
	}

	function retry() {
		loading = true;
		load();
	}

	onAccessChange(load);
	onMount(() => {
		userProfile.load();
		load();
		// Coming back to the tab, after connecting an agent or running a pipeline elsewhere, refreshes the page so finished steps tick off without a reload
		const onVisible = () => {
			if (document.visibilityState === 'visible') load();
		};
		document.addEventListener('visibilitychange', onVisible);
		return () => document.removeEventListener('visibilitychange', onVisible);
	});
</script>

<svelte:head>
	<title>{m.home_page_title()}</title>
</svelte:head>

{#snippet jumpBackIn()}
	{#if jumpItems.length === 0}
		<mm-panel heading={m.home_jump_heading()} icon="history" padding="default">
			<mm-text variant="dense" tone="secondary" block>{m.home_jump_empty()}</mm-text>
		</mm-panel>
	{:else}
		<mm-panel heading={m.home_jump_heading()} icon="history">
			<mm-list aria-label={m.home_jump_heading()}>
				{#each jumpItems as a (a.key)}
					<mm-list-item href={a.href || undefined} secondary={a.caption}>
						{#if a.provider}
							<mm-provider-logo slot="start" provider={a.provider} size="20" decorative
							></mm-provider-logo>
						{:else}
							<mm-icon slot="start" name={a.icon ?? 'table'} aria-hidden="true"></mm-icon>
						{/if}
						{a.name}
					</mm-list-item>
				{/each}
			</mm-list>
		</mm-panel>
	{/if}
{/snippet}

{#snippet needsAttention()}
	<mm-panel heading={m.home_attention_heading()} icon="flag" count={attention.length}>
		<mm-list>
			{#each attention as a (a.key)}
				<mm-list-item href={a.href || undefined} secondary={a.secondary || undefined}>
					{#if a.provider}
						<mm-provider-logo slot="start" provider={a.provider} size="20" decorative
						></mm-provider-logo>
					{:else}
						<mm-icon slot="start" name={a.icon} aria-hidden="true"></mm-icon>
					{/if}
					{a.label}
					{#if a.count !== undefined}
						<mm-text slot="end" variant="dense" numeric>{formatNumber(a.count)}</mm-text>
					{/if}
				</mm-list-item>
			{/each}
		</mm-list>
	</mm-panel>
{/snippet}

<div class="mm-stack">
	<div class="head">
		<mm-button icon="link" onclick={() => (connect = 'agent')}>{m.home_connect_button()}</mm-button>
	</div>

	<!-- The box is kept through loading and every state below, since asking needs nothing Home loads and a question half typed must not be lost -->
	<section class="hero">
		<!-- Setting up is work of its own and greets nobody, so its page has a title only for those who hear it -->
		<h1 class:mm-visually-hidden={!asks}>{asks ? greeting : m.nav_home()}</h1>
		{#if asks}
			{#if assistant.ready}
				<p>{m.assistant_home_intro()}</p>
			{/if}
			<AskMarmot
				gettingStarted={blank}
				connected={!blank || source !== 'none'}
				ownQuestions={canQuery && !blank}
				failedRun={failedRun && { id: failedRun.id, pipeline: failedRun.pipeline_name ?? '' }}
				assets={askAssets}
				settling={loading}
			/>
		{:else if settingUp}
			<div class="setup">
				<SetupSteps
					{steps}
					{done}
					failed={failedSource}
					found={foundLine}
					onmodel={() => assistant.refresh()}
					onlook={lookForClient}
					onend={endSetup}
				/>
			</div>
		{/if}
	</section>

	{#if asks && !loading && canManageIngestion && source === 'none' && !noAccess && !unreachable}
		<p class="unconnected">
			{m.home_needs_nothing_connected()}
			<mm-link href={resolve('/pipelines/new')}>{m.home_step_source_title()}</mm-link>
		</p>
	{/if}
	<NeedsYou
		{nothingThere}
		quiet={blank && (loading || settingUp || source === 'none') && !nothingThere}
		asking={toConfirm ?? !(noAccess || unreachable)}
	/>

	{#if loading}
		<div class="mm-split">
			<mm-panel heading={m.home_jump_heading()} icon="history" loading></mm-panel>
			<mm-panel heading={m.home_attention_heading()} icon="flag" loading></mm-panel>
		</div>
	{:else if noAccess}
		<NoAccess compact thing={m.home_no_access_thing()} />
	{:else if unreachable}
		<mm-callout tone="danger" heading={m.home_unreachable_heading()}>
			{m.home_unreachable_body()}
			<mm-button slot="actions" size="sm" icon="refresh" onclick={retry}>
				{m.home_retry()}
			</mm-button>
		</mm-callout>
	{:else}
		<!-- The land takes its room before it is known whether there is one, so on an empty Marmot nothing stands below it -->
		{#if asks && blank}<AskLater mayConnect={canManageModels} />{/if}
		<HomeLand
			{healthStep}
			connected={!blank || source !== 'none'}
			{settingUp}
			onlearned={load}
			bind:asking={toConfirm}
		/>
		{#if asks && !blank}<AskLater mayConnect={canManageModels} />{/if}
		{#if !settingUp && (jumpItems.length > 0 || !blank)}
			<div class:mm-split={attention.length > 0}>
				{@render jumpBackIn()}
				{#if attention.length > 0}{@render needsAttention()}{/if}
			</div>
		{:else if !settingUp && attention.length > 0}
			{@render needsAttention()}
		{/if}
	{/if}
</div>

{#if connect}
	<ConnectDrawer tab={connect} onClose={() => (connect = null)} />
{/if}

<style>
	.head {
		display: flex;
		justify-content: flex-end;
		gap: var(--space-2);
	}
	.hero {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		justify-items: center;
		gap: var(--space-5);
		padding-block: var(--space-4);
	}
	.setup {
		inline-size: min(47.5rem, 100%);
	}
	.unconnected {
		margin: 0;
		font: var(--text-caption);
		color: var(--mm-text-2);
		text-align: center;
	}
	.hero h1 {
		margin: 0;
		font: var(--text-display-title);
		letter-spacing: var(--tracking-display-title);
		text-align: center;
		text-wrap: balance;
	}
	.hero > p {
		margin: calc(-1 * var(--space-3)) 0 0;
		color: var(--mm-text-2);
		text-align: center;
	}
</style>
