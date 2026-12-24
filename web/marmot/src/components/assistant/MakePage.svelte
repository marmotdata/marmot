<script lang="ts">
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { m } from '#lib/paraglide/messages.js';
	import { PageError } from '#lib/pages/api.ts';
	import { pages } from '#lib/pages/state.svelte.ts';

	// Under an answer with results: one click keeps them as a page of the person's own, and from then on opens it.
	let {
		conversationId,
		questionId,
		messageId
	}: { conversationId: string; questionId: number; messageId: number } = $props();

	let making = $state(false);
	let error = $state('');
	const made = $derived(pages.of(questionId));

	async function make() {
		if (making) return;
		making = true;
		error = '';
		const from = page.url.pathname;
		try {
			const id = await pages.make(conversationId, questionId, messageId);
			// Whoever went on to something else meanwhile finds it under the answer
			if (page.url.pathname === from) await goto(resolve('/pages/[id]', { id }));
		} catch (err) {
			error =
				err instanceof PageError && err.code === 'not_found'
					? m.pages_error_answer_gone()
					: err instanceof Error
						? err.message
						: m.pages_error_failed();
		} finally {
			making = false;
		}
	}
</script>

{#if pages.available}
	<div class="make">
		{#if made}
			<mm-button
				size="sm"
				variant="secondary"
				icon="dashboard"
				href={resolve('/pages/[id]', { id: made })}
			>
				{m.pages_open()}
			</mm-button>
		{:else}
			<mm-button size="sm" variant="secondary" icon="dashboard" loading={making} onclick={make}>
				{m.pages_make()}
			</mm-button>
		{/if}
		{#if error}
			<mm-callout tone="warning" compact heading={m.pages_not_made()}>{error}</mm-callout>
		{/if}
	</div>
{/if}

<style>
	.make {
		display: grid;
		justify-items: start;
		gap: var(--space-2);
	}
</style>
