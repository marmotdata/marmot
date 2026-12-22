<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { formatRelativeTime } from '#lib/utils/format.ts';
	import { kindOfType, knowledgeKinds, loadKinds } from '#lib/knowledge/kinds.ts';
	import { visible } from '#lib/changes/view.ts';
	import type { AssistantItem } from '#lib/assistant/api.ts';
	import { addedItemIcon } from '#lib/assistant/registry.ts';

	// Things Marmot looked up, as rows the way Home's panels show them: a logo or kind icon, the name, one quiet line and a pill only when something needs attention. The server built every row from what the person may read, and each links to its page.
	let { items }: { items: AssistantItem[] } = $props();

	// A long list shows its first rows and folds the rest behind "Show N more", so one answer never takes the whole panel
	const FIRST = 3;
	let expanded = $state(false);
	const hidden = $derived(items.length > FIRST ? items.length - FIRST : 0);
	const shown = $derived(expanded || hidden === 0 ? items : items.slice(0, FIRST));

	const KIND_ICONS: Record<string, string> = {
		pipeline: 'extension',
		run: 'extension',
		asset: 'table',
		agent: 'smart-toy',
		agent_run: 'smart-toy',
		change: 'approval',
		glossary_term: 'menu-book',
		data_product: 'package-2',
		team: 'groups',
		knowledge: 'description'
	};

	// Knowledge entries take their kind's icon, which needs the kinds
	$effect(() => {
		if (items.some((i) => i.kind === 'knowledge' || i.kind === 'asset'))
			loadKinds().catch(() => {});
	});

	function icon(item: AssistantItem): string {
		return (
			kindOfType(item.type, $knowledgeKinds)?.icon ??
			KIND_ICONS[item.kind] ??
			addedItemIcon(item.kind) ??
			'flag'
		);
	}

	// A knowledge entry has Marmot as its provider, so it shows its kind's icon instead of a logo
	function provider(item: AssistantItem): string {
		if (item.kind === 'knowledge' || kindOfType(item.type, $knowledgeKinds)) return '';
		return item.provider?.toLowerCase() ?? '';
	}

	// Relative times sit mid-caption, so "Just now" drops its capital there, as on Home
	function ago(at: string): string {
		const text = formatRelativeTime(at);
		return text === m.common_just_now() ? text.toLocaleLowerCase() : text;
	}

	function secondary(item: AssistantItem): string {
		const detail = item.detail || item.type || '';
		const when = item.at ? ago(item.at) : '';
		if (detail && when) return m.assistant_item_line({ detail, when });
		return detail || when;
	}
</script>

<div class="found">
	<!-- One thing is a single row flush with the reply, not a labelled group of one -->
	<mm-list
		aria-label={items.length > 1 ? m.assistant_items_label() : undefined}
		style:--mm-list-inset={items.length > 1 ? 'var(--space-2)' : '0'}
	>
		{#each shown as item, i (i)}
			<mm-list-item href={item.href || undefined} secondary={secondary(item)}>
				{#if provider(item)}
					<mm-provider-logo slot="start" provider={provider(item)} size="20" decorative
					></mm-provider-logo>
				{:else}
					<mm-icon slot="start" name={icon(item)} aria-hidden="true"></mm-icon>
				{/if}
				{visible(item.name)}
				<!-- A row that leads somewhere reads as a link: the whole row opens its page, and the chevron says so -->
				{#if item.state || item.href}
					<span slot="end" class="mm-cluster" style="--mm-gap: var(--space-2); flex-wrap: nowrap">
						{#if item.state}
							<mm-status-pill state={item.state} live={item.state === 'running'}></mm-status-pill>
						{/if}
						{#if item.href}
							<mm-icon name="chevron-right" aria-hidden="true"></mm-icon>
						{/if}
					</span>
				{/if}
			</mm-list-item>
		{/each}
	</mm-list>
	{#if hidden > 0}
		<div>
			<mm-button
				size="sm"
				variant="text"
				expanded={expanded ? 'true' : 'false'}
				onclick={() => (expanded = !expanded)}
			>
				{expanded ? m.assistant_items_fewer() : m.assistant_items_more({ count: hidden })}
			</mm-button>
		</div>
	{/if}
</div>

<style>
	.found {
		display: grid;
		gap: var(--space-1);
		min-inline-size: 0;
	}
</style>
