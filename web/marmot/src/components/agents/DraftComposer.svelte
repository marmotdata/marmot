<script lang="ts">
	import '@marmotdata/elements/composer.js';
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
		/** Opens the same review page without a model. */
		onmanual: () => void;
	} = $props();
</script>

<div class="composer">
	<mm-composer
		label={m.agents_composer_label()}
		placeholder={m.agents_composer_placeholder()}
		submit-label={m.agents_draft_submit()}
		rows={4}
		{value}
		{error}
		loading={drafting}
		onmm-input={(e: CustomEvent<MmValueDetail>) => (value = e.detail.value)}
		onmm-submit={onsubmit}
	>
		<mm-button slot="footer" variant="text" disabled={drafting} onclick={onmanual}>
			{m.agents_start_scratch()}
		</mm-button>
	</mm-composer>
</div>

<style>
	.composer {
		inline-size: 100%;
	}
</style>
