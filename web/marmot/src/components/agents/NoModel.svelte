<script lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import type { ModelGap } from '#lib/agents/models.ts';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';

	// What the Agents pages say while agents have no model to run on, because none is connected or because none of those connected is the default, and that Settings is where either changes. As a callout it sits above agents that already exist.
	let { gap, callout = false }: { gap: Exclude<ModelGap, ''>; callout?: boolean } = $props();

	let canManage = $derived(holdsAtRoot($myAccess, 'models:manage'));
	let heading = $derived(
		gap === 'none' ? m.agents_no_model_heading() : m.agents_no_default_heading()
	);
	let body = $derived.by(() => {
		if (gap === 'none')
			return canManage ? m.agents_no_model_body() : m.agents_no_model_body_admin();
		return canManage ? m.agents_no_default_body() : m.agents_no_default_body_admin();
	});
	const href = resolve('/settings/models');
</script>

{#if callout}
	<mm-callout tone="warning" {heading}>
		{body}
		<mm-button slot="actions" size="sm" {href}>{m.agents_open_models()}</mm-button>
	</mm-callout>
{:else}
	<mm-empty-state {heading} description={body} seed={3}>
		<mm-button slot="action" variant="primary" {href}>{m.agents_open_models()}</mm-button>
	</mm-empty-state>
{/if}
