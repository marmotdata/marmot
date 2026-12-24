<script lang="ts">
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { untrack } from 'svelte';
	import { m } from '#lib/paraglide/messages.js';
	import { formatList } from '#lib/utils/format.ts';
	import type { Page, PageError, PagePart, PartEdit } from '#lib/pages/api.ts';
	import { blocksOf, sourcesOf } from '#lib/pages/figures.ts';
	import RichTextEditor from '#components/editor/RichTextEditor.svelte';
	import PageResults from './PageResults.svelte';

	// A page being edited where it stands: its title and words in fields, and each block moved or removed with the buttons beside it. A result is shown as it is, since only a query changes one.
	let {
		page,
		saving,
		error,
		onsave,
		oncancel,
		onreload
	}: {
		page: Page;
		saving: boolean;
		error: PageError | null;
		onsave: (title: string, parts: PartEdit[]) => void;
		oncancel: () => void;
		onreload: () => void;
	} = $props();

	interface Item {
		key: number;
		/** Its place on the page as it was; undefined for words added now. */
		at?: number;
		part: PagePart;
		text: string;
		/** Edited as it looks. The editor would lose a table and code, so words with either are edited as they are written. */
		rich: boolean;
	}

	/** The figures the results do not hold that are still in the words, so correcting one takes it off the line. */
	const unheld = (item: Item) => (item.part.stale ?? []).filter((f) => item.text.includes(f));
	const unheldLine = (item: Item) => {
		const figures = unheld(item);
		return figures.length
			? m.pages_words_unheld({ count: figures.length, figures: formatList(figures) })
			: '';
	};

	const rich = (text: string) => !/(?:^|\n)\s*\||```|</.test(text);

	let title = $state(untrack(() => page.title));
	let items = $state<Item[]>(
		untrack(() =>
			page.parts.map((part, at) => ({
				key: at,
				at,
				part,
				text: part.text ?? '',
				rich: rich(part.text ?? '')
			}))
		)
	);
	let nextKey = untrack(() => page.parts.length);
	let missing = $state(false);
	const named = $derived(sourcesOf(page.parts).length > 1);

	function move(i: number, by: number) {
		const next = [...items];
		[next[i], next[i + by]] = [next[i + by], next[i]];
		items = next;
	}

	function add() {
		items = [...items, { key: nextKey++, part: { kind: 'words' }, text: '', rich: true }];
	}

	function save() {
		missing = !title.trim();
		if (missing) return;
		// Words left empty are words taken off
		const kept = items.filter((item) => item.part.kind === 'result' || item.text.trim());
		onsave(
			title,
			kept.map((item) =>
				item.part.kind === 'words' ? { part: item.at, text: item.text } : { part: item.at }
			)
		);
	}
</script>

<form
	class="editor"
	onsubmit={(e) => {
		e.preventDefault();
		save();
	}}
>
	<mm-text-field
		label={m.pages_title_label()}
		value={title}
		error={missing ? m.pages_title_missing() : ''}
		onmm-input={(e: CustomEvent<MmValueDetail>) => (title = e.detail.value)}
	></mm-text-field>

	{#each items as item, i (item.key)}
		<div class="item">
			<div class="body">
				{#if item.part.kind === 'words' && item.rich}
					<div class="text" role="group" aria-label={m.pages_text_label()}>
						<RichTextEditor bind:value={item.text} placeholder={m.pages_text_placeholder()} />
						{#if unheldLine(item)}
							<mm-text variant="caption" tone="secondary" block>{unheldLine(item)}</mm-text>
						{/if}
					</div>
				{:else if item.part.kind === 'words'}
					<mm-textarea
						label={m.pages_text_label()}
						autosize
						rows={3}
						value={item.text}
						help={unheldLine(item)}
						onmm-input={(e: CustomEvent<MmValueDetail>) => (item.text = e.detail.value)}
					></mm-textarea>
				{:else}
					{#each blocksOf([item.part]) as block (block.at)}
						{#if block.kind !== 'words'}<PageResults {block} {named} />{/if}
					{/each}
				{/if}
			</div>
			<div class="tools">
				<mm-button
					size="sm"
					variant="ghost"
					icon="arrow-upward"
					label={m.pages_move_up()}
					disabled={i === 0}
					onclick={() => move(i, -1)}
				></mm-button>
				<mm-button
					size="sm"
					variant="ghost"
					icon="arrow-downward"
					label={m.pages_move_down()}
					disabled={i === items.length - 1}
					onclick={() => move(i, 1)}
				></mm-button>
				<mm-button
					size="sm"
					variant="ghost"
					icon="delete"
					label={m.pages_remove()}
					disabled={items.length === 1}
					onclick={() => (items = items.filter((other) => other.key !== item.key))}
				></mm-button>
			</div>
		</div>
	{/each}

	<div>
		<mm-button size="sm" variant="secondary" icon="add" onclick={add}>
			{m.pages_add_text()}
		</mm-button>
	</div>

	{#if error}
		<mm-callout tone="danger" heading={m.pages_not_saved()}>
			{error.message}
			{#if error.code === 'changed'}
				<mm-button slot="actions" size="sm" onclick={onreload}>{m.pages_load_again()}</mm-button>
			{/if}
		</mm-callout>
	{/if}

	<div class="end">
		<mm-button disabled={saving} onclick={oncancel}>{m.common_cancel()}</mm-button>
		<mm-button variant="primary" loading={saving} onclick={save}>{m.common_save()}</mm-button>
	</div>
</form>

<style>
	.editor {
		display: grid;
		gap: var(--space-6);
		min-inline-size: 0;
	}
	.item {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto;
		gap: var(--space-2) var(--space-4);
	}
	.body {
		min-inline-size: 0;
	}
	.text {
		display: grid;
		gap: var(--space-2);
	}
	.tools {
		display: flex;
		flex-direction: column;
	}
	@media (max-width: 640px) {
		.item {
			grid-template-columns: minmax(0, 1fr);
		}
		.tools {
			flex-direction: row;
			justify-content: end;
			order: -1;
		}
	}
	/* Save stays in reach however long the page is */
	.end {
		position: sticky;
		inset-block-end: 0;
		display: flex;
		justify-content: end;
		gap: var(--space-2);
		padding-block: var(--space-3);
		background: var(--mm-paper);
		border-block-start: 1px solid var(--mm-rule);
	}
</style>
