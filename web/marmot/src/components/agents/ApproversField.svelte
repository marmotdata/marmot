<script lang="ts">
	import OwnerField from '#components/product/OwnerField.svelte';
	import { m } from '#lib/paraglide/messages.js';
	import type { Owner } from '#lib/dataproducts/types.ts';
	import type { AgentApprover } from '#lib/agents/api.ts';

	// Who approves a change: people and teams, picked by name the way owners are.
	let {
		approvers = $bindable(),
		label,
		error = ''
	}: { approvers: AgentApprover[]; label: string; error?: string } = $props();

	const toOwner = (a: AgentApprover): Owner => ({ ...a, name: a.name || a.username || a.id });
	const fromOwner = (o: Owner): AgentApprover => ({
		type: o.type,
		id: o.id,
		name: o.name,
		username: o.username,
		profile_picture: o.profile_picture
	});
</script>

<OwnerField
	bind:owners={() => approvers.map(toOwner), (owners) => (approvers = owners.map(fromOwner))}
	{label}
	help={m.agents_approvers_help()}
	{error}
/>
