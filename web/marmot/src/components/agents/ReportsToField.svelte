<script lang="ts">
	import OwnerField from '#components/product/OwnerField.svelte';
	import { m } from '#lib/paraglide/messages.js';
	import type { ReportsTo } from '#lib/agents/api.ts';

	// Who is told when a run finishes: one person or one team, picked by name the way owners are. Left empty, it is whoever saves the agent.
	let { value = $bindable(), error = '' }: { value: ReportsTo | null; error?: string } = $props();
</script>

<OwnerField
	bind:owners={
		() => (value ? [{ ...value, name: value.name || value.id }] : []),
		(owners) => {
			// The last one picked replaces the one before it
			const last = owners.at(-1);
			value = last ? { type: last.type, id: last.id, name: last.name } : null;
		}
	}
	label={m.agents_reports_label()}
	help={m.agents_reports_help()}
	{error}
/>
