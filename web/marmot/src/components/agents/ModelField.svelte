<script lang="ts">
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import { modelAndLocation } from '#lib/models/location.ts';
	import { modelLabel, modelRemoved, type AgentModels } from '#lib/agents/models.ts';

	// Which model connection the agent runs on, or with none given one for another part of its work. The default follows whatever Settings says; a removed one stays chosen until the person picks another, since moving an agent to a different model is their decision.
	let {
		value = $bindable(),
		models,
		defaultName = '',
		label = '',
		none = '',
		without = '',
		error = ''
	}: {
		value: string;
		models: AgentModels;
		defaultName?: string;
		label?: string;
		/** What choosing no model means, for another part of the work. */
		none?: string;
		/** A connection that makes no sense here. */
		without?: string;
		error?: string;
	} = $props();

	let removed = $derived(none ? m.agents_model_other_removed() : m.agents_model_removed_choose());
</script>

<mm-select
	label={label || m.agents_model_label()}
	help={none ? '' : m.agents_model_help()}
	error={error || (modelRemoved(models, value) ? removed : '')}
	{value}
	style="inline-size: min(28rem, 100%)"
	onmm-change={(e: CustomEvent<MmValueDetail>) => (value = e.detail.value)}
>
	<mm-option value="" label={none || modelLabel(models, '', defaultName)}></mm-option>
	{#each models.connections.filter((c) => c.id !== without || c.id === value) as connection (connection.id)}
		<mm-option
			value={connection.id}
			label={connection.name}
			description={modelAndLocation(connection)}
		></mm-option>
	{/each}
</mm-select>
