<script lang="ts">
	import '@marmotdata/elements/combobox.js';
	import '@marmotdata/elements/filter-pill.js';
	import '@marmotdata/elements/toolbar.js';
	import { BladeSlot } from '#lib/mm/index.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { CATALOGUE, type Blueprint } from '#lib/agents/blueprints.ts';
	import { pluginName } from '#lib/agents/events.ts';
	import {
		GROUP_PREVIEW,
		LIST_PAGE_SIZE,
		STARTER_GROUPS,
		filterStarters,
		groupCounts,
		pageOf,
		pluginsUsed,
		type StarterGroup
	} from '#lib/agents/starters.ts';
	import ReadyMadeRows from './ReadyMadeRows.svelte';

	// Every ready-made agent in one blade, found by search, plugin or group. Under All each group shows its first few with the way to the rest; one group is a single list a page at a time, which never scrolls inside itself. Escape, the close button and a press outside close it, and focus goes back to the link that opened it.
	let {
		items,
		href,
		onpick,
		onClose
	}: {
		items: Blueprint[];
		href?: (blueprint: Blueprint) => string;
		onpick?: (blueprint: Blueprint) => void;
		onClose: () => void;
	} = $props();

	let term = $state('');
	let plugin = $state('');
	/** The chosen group, or empty for All. */
	let group = $state<StarterGroup | ''>('');
	let page = $state(1);

	function groupLabel(g: StarterGroup): string {
		switch (g) {
			case 'alerts':
				return m.agents_ready_made_group_alerts();
			case 'pods_and_releases':
				return m.agents_ready_made_group_pods_and_releases();
			case 'pull_requests':
				return m.agents_ready_made_group_pull_requests();
			case 'runs_and_tables':
				return m.agents_ready_made_group_runs_and_tables();
			case 'schedules':
				return m.agents_ready_made_group_schedules();
		}
	}

	function nameOf(id: string): string {
		return id === CATALOGUE ? m.agents_source_catalogue() : pluginName(id);
	}

	let plugins = $derived(
		pluginsUsed(items)
			.map((id) => ({
				id,
				name: nameOf(id),
				count: items.filter((i) => i.uses.includes(id)).length
			}))
			.sort((a, b) => a.name.localeCompare(b.name))
	);
	let hits = $derived(
		filterStarters(items, { term, plugin }, (b) =>
			[groupLabel(b.group), ...b.uses.map(nameOf)].join(' ')
		)
	);
	let counts = $derived(groupCounts(hits));
	// A group the search has emptied is no longer there to show
	let shownGroup = $derived(counts.some((c) => c.group === group) ? group : '');
	let inGroup = $derived(hits.filter((b) => b.group === shownGroup));
	let paged = $derived(pageOf(inGroup, page));

	function show(next: StarterGroup | '') {
		group = next;
		page = 1;
	}
</script>

<BladeSlot label={m.agents_ready_made_blade()}>
	<mm-details-blade heading={m.agents_ready_made_blade()} closable onmm-close={onClose}>
		<div class="body mm-stack">
			<mm-toolbar label={m.agents_ready_made_filters()}>
				<mm-search-field
					label={m.agents_ready_made_search()}
					hide-label
					placeholder={m.agents_ready_made_search()}
					value={term}
					style="inline-size: min(18rem, 100%)"
					onmm-input={(e: CustomEvent<{ value: string }>) => {
						term = e.detail.value;
						page = 1;
					}}
				></mm-search-field>
				<mm-combobox
					label={m.agents_ready_made_plugin()}
					hide-label
					placeholder={m.agents_ready_made_all_plugins()}
					value={plugin}
					style="inline-size: 14rem"
					onmm-change={(e: CustomEvent<{ value: string }>) => {
						plugin = e.detail.value;
						page = 1;
					}}
				>
					{#each plugins as p (p.id)}
						<mm-option
							value={p.id}
							provider={p.id === CATALOGUE ? undefined : p.id}
							icon={p.id === CATALOGUE ? 'menu-book' : undefined}
							meta={String(p.count)}
						>
							{p.name}
						</mm-option>
					{/each}
				</mm-combobox>
			</mm-toolbar>

			{#if counts.length}
				<div class="chips" role="group" aria-label={m.agents_ready_made_show()}>
					<mm-filter-pill
						pressed={shownGroup === ''}
						count={hits.length}
						onmm-change={() => show('')}
					>
						{m.agents_ready_made_all()}
					</mm-filter-pill>
					{#each counts as c (c.group)}
						<mm-filter-pill
							pressed={shownGroup === c.group}
							count={c.count}
							onmm-change={() => show(c.group)}
						>
							{groupLabel(c.group)}
						</mm-filter-pill>
					{/each}
				</div>

				{#if shownGroup === ''}
					{#each STARTER_GROUPS as g (g)}
						{@const all = hits.filter((b) => b.group === g)}
						{#if all.length}
							<section class="group">
								<mm-text variant="label" block>{groupLabel(g)}</mm-text>
								<ReadyMadeRows
									items={all.slice(0, GROUP_PREVIEW)}
									line="short"
									label={groupLabel(g)}
									{href}
									{onpick}
								/>
								{#if all.length > GROUP_PREVIEW}
									<div>
										<mm-button variant="text" size="sm" onclick={() => show(g)}>
											{m.agents_ready_made_show_all({ count: all.length })}
										</mm-button>
									</div>
								{/if}
							</section>
						{/if}
					{/each}
				{:else}
					<ReadyMadeRows
						items={paged.rows}
						line="short"
						label={groupLabel(shownGroup)}
						{href}
						{onpick}
					/>
					{#if inGroup.length > LIST_PAGE_SIZE}
						<mm-pagination
							variant="compact"
							page={paged.page}
							page-size={LIST_PAGE_SIZE}
							total={inGroup.length}
							label={m.agents_ready_made_pages()}
							onmm-page-change={(e: CustomEvent<{ page: number }>) => (page = e.detail.page)}
						></mm-pagination>
					{/if}
				{/if}
			{:else}
				<mm-empty-state compact heading={m.agents_ready_made_none()}></mm-empty-state>
			{/if}
		</div>
	</mm-details-blade>
</BladeSlot>

<style>
	.body {
		padding: var(--space-5);
		--mm-gap: var(--space-4);
	}
	.chips {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	.group {
		display: grid;
		gap: var(--space-2);
	}
</style>
