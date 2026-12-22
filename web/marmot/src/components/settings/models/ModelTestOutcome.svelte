<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import type { ModelTestResult } from '#lib/models/api.ts';

	// What a test of a model connection found: the server's message, and a warning when the connection works but is set up in a way that will cause trouble
	let { result }: { result: ModelTestResult } = $props();
</script>

<div class="mm-stack" style="--mm-gap: var(--space-3)" aria-live="polite">
	<mm-callout
		tone={result.ok ? 'success' : 'danger'}
		heading={result.ok ? m.models_test_ok_heading() : m.models_test_failed_heading()}
		compact
	>
		{result.message}
		{#if result.ok && result.reported_model}
			{m.models_test_reported({ model: result.reported_model, ms: result.latency_ms })}
		{/if}
	</mm-callout>
	{#if result.warning}
		<mm-callout tone="warning" compact>{result.warning}</mm-callout>
	{/if}
</div>
