<script lang="ts">
	import '@marmotdata/elements/editable-title.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import { NAME_MAX, type AgentDraft } from '#lib/agents/draft.ts';

	// An agent's name, renamed in place. New agent and Edit agent both lead with it.
	let { draft = $bindable(), error = '' }: { draft: AgentDraft; error?: string } = $props();
</script>

<mm-editable-title
	label={m.common_name()}
	placeholder={m.agents_untitled()}
	value={draft.name}
	maxlength={NAME_MAX}
	onmm-change={(e: CustomEvent<MmValueDetail>) => (draft.name = e.detail.value)}
></mm-editable-title>
{#if error}<span class="mm-help mm-help--error">{error}</span>{/if}
