<script lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import type { ModelGap } from '#lib/agents/models.ts';

	// What the Agents pages say while agents have no model to run on, and where that changes. Agents can still be written and saved, so it sits above the page rather than in its place.
	let { gap }: { gap: Exclude<ModelGap, ''> } = $props();

	let heading = $derived(
		gap === 'none'
			? m.agents_no_model_heading()
			: gap === 'no-default'
				? m.agents_no_default_heading()
				: m.agents_model_unavailable_heading()
	);
	let body = $derived(
		gap === 'none'
			? m.agents_no_model_body()
			: gap === 'no-default'
				? m.agents_no_default_body()
				: m.agents_model_unavailable_body()
	);
</script>

<mm-callout tone="warning" {heading}>
	{body}
	<mm-button slot="actions" size="sm" href={resolve('/settings/models')}>
		{m.agents_open_models()}
	</mm-button>
</mm-callout>
