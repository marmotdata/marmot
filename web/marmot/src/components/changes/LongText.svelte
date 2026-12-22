<script lang="ts">
	import '@marmotdata/elements/code-sample.js';
	import { m } from '#lib/paraglide/messages.js';
	import { visible } from '#lib/changes/view.ts';
	import { formatNumber } from '#lib/utils/format.ts';

	// Text written by a plugin, a model or a person, as plain text and never as markup or a link. A long one shows its start and a button that says how much there is, so nothing is cut without a word.
	let {
		text,
		limit = 400,
		code = false,
		json = false
	}: {
		text: string;
		limit?: number;
		/** In a code block, for a diff or a document. */
		code?: boolean;
		json?: boolean;
	} = $props();

	const MAX_LINES = 30;

	let open = $state(false);
	let whole = $derived(json ? text : visible(text));
	let start = $derived.by(() => {
		const lines = whole.split('\n');
		let cut = lines.length > MAX_LINES ? lines.slice(0, MAX_LINES).join('\n') : whole;
		// Whole characters, so a cut never leaves half of one
		if (cut.length > limit) cut = [...cut].slice(0, limit).join('');
		return cut;
	});
	let long = $derived(start.length < whole.length);
	let shown = $derived(open || !long ? whole : start + '…');
</script>

{#if code}
	<mm-code-sample language={json ? 'json' : 'text'} wrap code={shown}></mm-code-sample>
{:else}
	<span class="text" dir="auto">{shown}</span>
{/if}
{#if long}
	<mm-button
		variant="text"
		size="sm"
		class="more"
		expanded={open ? 'true' : 'false'}
		onclick={() => (open = !open)}
	>
		{open
			? m.changes_show_less()
			: m.changes_show_all_characters({ count: formatNumber(whole.length) })}
	</mm-button>
{/if}

<style>
	.text {
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		unicode-bidi: isolate;
	}
	.more {
		justify-self: start;
	}
</style>
