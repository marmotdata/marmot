<script lang="ts">
	import '@marmotdata/elements/editable-title.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import { NAME_MAX, type AgentDraft } from '#lib/agents/draft.ts';
	import { storyOf } from '#lib/agents/steps.ts';

	// An agent's name, renamed in place, and the whole agent in one sentence built from its parts, its key nouns bold. New agent and Edit agent both lead with the name, and give the sentence above the steps, with the agent's words between.
	let {
		draft = $bindable(),
		plugins,
		error = '',
		title = true,
		story = true
	}: {
		draft: AgentDraft;
		/** Each served source's plugin, for naming what it looks at. */
		plugins: Record<string, string>;
		error?: string;
		/** Shows the name. */
		title?: boolean;
		/** Shows the sentence. */
		story?: boolean;
	} = $props();

	let sentence = $derived(story ? storyOf(draft, plugins) : []);
</script>

{#if title}
	<mm-editable-title
		label={m.common_name()}
		placeholder={m.agents_untitled()}
		value={draft.name}
		maxlength={NAME_MAX}
		onmm-change={(e: CustomEvent<MmValueDetail>) => (draft.name = e.detail.value)}
	></mm-editable-title>
	{#if error}<span class="mm-help mm-help--error">{error}</span>{/if}
{/if}
{#if story}
	<p class="story">
		{#each sentence as run, i (i)}{#if run.strong}<b>{run.text}</b>{:else}{run.text}{/if}{/each}
	</p>
{/if}

<style>
	.story {
		margin: 0;
		max-width: 70ch;
		color: var(--mm-text);
		font: var(--text-body);
	}
	.story b {
		font-weight: 600;
	}
</style>
