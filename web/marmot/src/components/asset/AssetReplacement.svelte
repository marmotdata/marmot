<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { mrnQualifiedName } from '#lib/mrn.ts';
	import { searchAssets } from '#lib/dataproducts/assets.ts';
	import type { Asset } from '#lib/assets/types.ts';

	// "Add replacement" in the header of a table: a popover that offers the tables called much like it, with a button per table that applies at once.
	let { asset, onchoose }: { asset: Asset; onchoose: (table: Asset) => Promise<boolean> } =
		$props();

	let open = $state(false);
	let query = $state('');
	let results = $state<Asset[]>([]);
	let loading = $state(false);
	let saving = $state(false);
	let timer: ReturnType<typeof setTimeout> | undefined;
	let asked = 0;

	const isTable = (a: Asset) =>
		['table', 'view', 'dataset'].some((k) => (a.type || '').toLowerCase().includes(k));

	// orders_old and orders_v2 are both found by orders
	const stem = $derived(
		asset.name.replace(/[_\-.](old|legacy|deprecated|archive|backup|bak|tmp|v?\d+)$/i, '')
	);

	function onInput(value: string) {
		query = value;
		clearTimeout(timer);
		timer = setTimeout(search, 200);
	}

	async function search() {
		const turn = ++asked;
		loading = true;
		try {
			const found = await searchAssets(query.trim() || stem, 30);
			if (turn === asked) results = found.filter((a) => a.id !== asset.id && isTable(a));
		} catch {
			if (turn === asked) results = [];
		} finally {
			if (turn === asked) loading = false;
		}
	}

	function onToggle(e: CustomEvent<{ open: boolean }>) {
		open = e.detail.open;
		if (open && results.length === 0) search();
	}

	async function choose(table: Asset) {
		saving = true;
		if (await onchoose(table)) open = false;
		saving = false;
	}
</script>

<mm-popover label={m.asset_page_add_replacement()} {open} onmm-toggle={onToggle}>
	<mm-button slot="trigger" variant="ghost" size="sm" icon="add">
		{m.asset_page_add_replacement()}
	</mm-button>
	<div class="mm-stack" style="--mm-gap: var(--space-2); min-inline-size: 18rem">
		<mm-search-field
			label={m.asset_page_find_replacement()}
			hide-label
			placeholder={m.asset_page_find_replacement()}
			value={query}
			autofocus
			onmm-input={(e: CustomEvent<{ value: string }>) => onInput(e.detail.value)}
		></mm-search-field>
		{#if loading && results.length === 0}
			<mm-skeleton count={3}></mm-skeleton>
		{:else if results.length === 0}
			<mm-text variant="dense" tone="secondary" block>{m.asset_page_no_tables_found()}</mm-text>
		{:else}
			<mm-list dense aria-label={m.asset_page_replacement_results()}>
				{#each results as table (table.id)}
					<mm-list-item secondary={mrnQualifiedName(table.mrn)}>
						{table.name}
						<mm-button slot="end" size="sm" disabled={saving} onclick={() => choose(table)}>
							{m.asset_page_add_button()}
						</mm-button>
					</mm-list-item>
				{/each}
			</mm-list>
		{/if}
	</div>
</mm-popover>
