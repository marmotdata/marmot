<script lang="ts">
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import { modelAndLocation } from '#lib/models/location.ts';
	import { modelLabel, modelRemoved, type AgentModels } from '#lib/agents/models.ts';

	// Which model connection the agent runs on. The default follows whatever Settings says; a removed one stays chosen until the person picks another, since moving an agent to a different model is their decision.
	let {
		value = $bindable(),
		models,
		defaultName = '',
		error = ''
	}: { value: string; models: AgentModels; defaultName?: string; error?: string } = $props();
</script>

<mm-select
	label={m.agents_model_label()}
	help={m.agents_model_help()}
	error={error || (modelRemoved(models, value) ? m.agents_model_removed_choose() : '')}
	{value}
	style="inline-size: min(28rem, 100%)"
	onmm-change={(e: CustomEvent<MmValueDetail>) => (value = e.detail.value)}
>
	<mm-option value="" label={modelLabel(models, '', defaultName)}></mm-option>
	{#each models.connections as connection (connection.id)}
		<mm-option
			value={connection.id}
			label={connection.name}
			description={modelAndLocation(connection)}
		></mm-option>
	{/each}
</mm-select>
