<script lang="ts">
	import '@marmotdata/elements/composer.js';
	import '@marmotdata/elements/chat-step.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';

	// Where a new agent starts: one box for what it should do, in the person's own words, with the two ways forward in its bar (set up manually, or draft).
	let {
		value = $bindable(''),
		error = '',
		drafting = false,
		onsubmit,
		onmanual
	}: {
		value?: string;
		error?: string;
		drafting?: boolean;
		onsubmit: () => void;
		/** Opens the same review page without a model. Left out where that is what submitting does. */
		onmanual?: () => void;
	} = $props();
</script>

<div class="composer">
	<mm-composer
		label={m.agents_composer_label()}
		placeholder={m.agents_composer_placeholder()}
		submit-label={onmanual ? m.agents_draft_submit() : m.common_continue()}
		rows={4}
		{value}
		{error}
		loading={drafting}
		onmm-input={(e: CustomEvent<MmValueDetail>) => (value = e.detail.value)}
		onmm-submit={onsubmit}
	>
		{#if onmanual}
			<mm-button slot="footer" variant="text" disabled={drafting} onclick={onmanual}>
				{m.agents_start_scratch()}
			</mm-button>
		{/if}
	</mm-composer>
	{#if drafting}
		<mm-chat-step state="running" role="status">{m.agents_drafting()}</mm-chat-step>
	{/if}
</div>

<style>
	.composer {
		display: grid;
		gap: var(--space-3);
		inline-size: 100%;
	}
</style>
