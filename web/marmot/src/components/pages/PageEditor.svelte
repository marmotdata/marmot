<script lang="ts">
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { onMount, tick, untrack } from 'svelte';
	import { m } from '#lib/paraglide/messages.js';
	import { formatList } from '#lib/utils/format.ts';
	import { useUnsavedChangesGuard } from '#lib/utils/unsavedChanges.svelte.ts';
	import { PageError, type Page, type PagePart, type PartEdit } from '#lib/pages/api.ts';
	import { blocksOf, sourcesOf, takesUnit, withUnit } from '#lib/pages/figures.ts';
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
		/** The unit of its figure or chart. */
		unit: string;
		/** Edited as it looks. The editor would lose a table, code, an image and a few other things, so words with any are edited as they are written. */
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

	const rich = (text: string) => !/\||```|<|~~|!\[|\[[ xX]\]|(?:^|\n)\s*#{4}/.test(text);

	let title = $state(untrack(() => page.title));
	let items = $state<Item[]>(
		untrack(() =>
			page.parts.map((part, at) => ({
				key: at,
				at,
				part,
				text: part.text ?? '',
				unit: part.result?.unit ?? '',
				rich: rich(part.text ?? '')
			}))
		)
	);
	let nextKey = untrack(() => page.parts.length);
	let missing = $state(false);
	let invalid = $state<PageError | null>(null);
	const shownError = $derived(invalid ?? error);
	/** Words added now, which take the cursor. */
	let added = $state(-1);
	let form = $state<HTMLFormElement>();
	const named = $derived(sourcesOf(page.parts).length > 1);

	const changed = (item: Item) =>
		item.part.kind === 'words'
			? item.text !== (item.part.text ?? '')
			: item.unit.trim() !== (item.part.result?.unit ?? '');
	const dirty = $derived(
		title !== page.title ||
			items.length !== page.parts.length ||
			items.some((item, i) => item.at !== i || changed(item))
	);
	const guard = useUnsavedChangesGuard(() => dirty && !saving);
	/** What waits for the person to say that their changes may go. */
	let discarding = $state<(() => void) | null>(null);

	function leave(then: () => void) {
		if (dirty) discarding = then;
		else then();
	}

	// The buttons that brought them here are gone, and a hidden text is what "Edit text" was about
	const first = untrack(() => page.parts.findIndex((part) => part.hidden));
	onMount(() => {
		if (first < 0 || !items[first].rich) form?.focus({ preventScroll: true });
	});

	const focusOn = async (key: number, what: string) => {
		await tick();
		form?.querySelector<HTMLElement>(`[data-key="${key}"] [data-do="${what}"]`)?.focus();
	};

	function remove(i: number) {
		items = items.filter((_, other) => other !== i);
		void focusOn(items[Math.min(i, items.length - 1)].key, 'remove');
	}

	function move(i: number, by: number) {
		const next = [...items];
		[next[i], next[i + by]] = [next[i + by], next[i]];
		items = next;
		const to = i + by;
		const end = by < 0 ? to === 0 : to === next.length - 1;
		void focusOn(next[to].key, by < 0 !== end ? 'up' : 'down');
	}

	function add() {
		added = nextKey;
		items = [...items, { key: nextKey++, part: { kind: 'words' }, text: '', unit: '', rich: true }];
	}

	function save() {
		missing = !title.trim();
		invalid = null;
		if (missing) return;
		// Words left empty are words taken off
		const kept = items.filter((item) => item.part.kind === 'result' || item.text.trim());
		if (kept.length === 0) {
			invalid = new PageError('invalid');
			return;
		}
		onsave(
			title,
			kept.map((item) =>
				item.at !== undefined && !changed(item)
					? { part: item.at }
					: item.part.kind === 'words'
						? { part: item.at, text: item.text }
						: { part: item.at, unit: item.unit.trim() }
			)
		);
	}
</script>

<form
	bind:this={form}
	class="editor"
	tabindex="-1"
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
		<div class="item" role="group" aria-label={m.pages_part({ number: i + 1 })} data-key={item.key}>
			<div class="body">
				{#if item.part.kind === 'words' && item.rich}
					<div class="text">
						<RichTextEditor
							bind:value={item.text}
							simple
							label={m.pages_text_label()}
							placeholder={m.pages_text_placeholder()}
							focused={item.key === added || item.at === first}
						/>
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
					{#each blocksOf( [changed(item) ? withUnit(item.part, item.unit.trim()) : item.part] ) as block (block.at)}
						{#if block.kind !== 'words'}<PageResults {block} {named} />{/if}
					{/each}
					{#if takesUnit(item.part)}
						<mm-text-field
							class="unit"
							label={m.pages_unit_label()}
							help={m.pages_unit_help()}
							value={item.unit}
							onmm-input={(e: CustomEvent<MmValueDetail>) => (item.unit = e.detail.value)}
						></mm-text-field>
					{/if}
				{/if}
			</div>
			<div class="tools">
				<mm-button
					size="sm"
					variant="ghost"
					icon="arrow-upward"
					label={m.pages_move_up()}
					disabled={i === 0}
					data-do="up"
					onclick={() => move(i, -1)}
				></mm-button>
				<mm-button
					size="sm"
					variant="ghost"
					icon="arrow-downward"
					label={m.pages_move_down()}
					disabled={i === items.length - 1}
					data-do="down"
					onclick={() => move(i, 1)}
				></mm-button>
				<mm-button
					size="sm"
					variant="ghost"
					icon="delete"
					label={m.pages_remove()}
					disabled={items.length === 1}
					data-do="remove"
					onclick={() => remove(i)}
				></mm-button>
			</div>
		</div>
	{/each}

	<div>
		<mm-button size="sm" variant="secondary" icon="add" onclick={add}>
			{m.pages_add_text()}
		</mm-button>
	</div>

	{#if shownError}
		<mm-callout tone="danger" heading={m.pages_not_saved()}>
			{shownError.message}
			{#if shownError.code === 'changed'}
				<mm-button slot="actions" size="sm" onclick={() => leave(onreload)}>
					{m.pages_load_again()}
				</mm-button>
			{/if}
		</mm-callout>
	{/if}

	<div class="end">
		<mm-button disabled={saving} onclick={() => leave(oncancel)}>{m.common_cancel()}</mm-button>
		<mm-button variant="primary" loading={saving} onclick={save}>{m.common_save()}</mm-button>
	</div>
</form>

<mm-confirm-dialog
	open={guard.showConfirm || discarding !== null}
	heading={m.common_discard_prompt()}
	body={m.pages_unsaved_body()}
	confirm-label={m.common_discard()}
	cancel-label={m.common_keep_editing()}
	onmm-confirm={() => {
		const then = discarding;
		discarding = null;
		if (then) then();
		else guard.confirmDiscard();
	}}
	onmm-close={(e: CustomEvent<{ returnValue?: string }>) => {
		if (e.detail?.returnValue === 'confirm') return;
		discarding = null;
		guard.cancelDiscard();
	}}
></mm-confirm-dialog>

<style>
	.editor {
		display: grid;
		gap: var(--space-6);
		min-inline-size: 0;
	}
	.editor:focus {
		outline: none;
	}
	.item {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto;
		gap: var(--space-2) var(--space-4);
	}
	.body {
		display: grid;
		gap: var(--space-3);
		min-inline-size: 0;
	}
	.text {
		display: grid;
		gap: var(--space-2);
	}
	.unit {
		max-inline-size: 20rem;
	}
	.tools {
		display: flex;
		flex-direction: column;
	}
	@media (pointer: coarse) {
		.tools {
			gap: var(--space-2);
		}
		.tools mm-button::part(button) {
			min-inline-size: 44px;
			min-block-size: 44px;
		}
	}
	@container (max-width: 640px) {
		.end {
			--under: var(--space-4);
		}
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
		/* The app's own padding is under the page, where what scrolls by would show */
		inset-block-end: calc(var(--under, var(--space-8)) * -1);
		display: flex;
		justify-content: end;
		gap: var(--space-2);
		padding-block: var(--space-3);
		background: var(--mm-paper);
		border-block-start: 1px solid var(--mm-rule);
	}
</style>
