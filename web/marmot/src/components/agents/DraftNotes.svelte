<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import type { AgentDraftQuestion } from '#lib/agents/api.ts';
	import DraftQuestions from './DraftQuestions.svelte';

	// What a draft left for the person under its steps: the questions that block it, the defaults it chose and what is worth checking before saving. New agent and Edit agent both show them after a draft.
	let {
		questions,
		assumptions,
		dropped,
		drafting,
		onanswer
	}: {
		questions: AgentDraftQuestion[];
		assumptions: string[];
		dropped: string[];
		drafting: boolean;
		onanswer: (question: string, answer: string) => void;
	} = $props();
</script>

{#if questions.length}
	<section class="part" aria-labelledby="part-questions" aria-busy={drafting}>
		<h3 id="part-questions" class="part-heading">{m.agents_part_questions()}</h3>
		<DraftQuestions {questions} {drafting} {onanswer} />
	</section>
{/if}

{#if assumptions.length}
	<div class="assumed">
		<span class="assumed-term">{m.agents_part_assumed()}</span>
		<ul class="assumptions" role="list">
			{#each assumptions as assumption (assumption)}
				<li>{assumption}</li>
			{/each}
		</ul>
	</div>
{/if}

{#if dropped.length}
	<mm-callout tone="info" compact heading={m.agents_part_dropped()}>
		<ul class="plain">
			{#each dropped as note (note)}
				<li>{note}</li>
			{/each}
		</ul>
	</mm-callout>
{/if}

<style>
	.part {
		display: grid;
		gap: var(--space-3);
		padding-block-start: var(--space-5);
		border-block-start: 1px solid var(--mm-rule);
	}
	.part-heading {
		margin: 0;
		color: var(--mm-text);
		font: var(--text-heading-sm);
	}
	/* Defaults the draft chose, quiet and on one line where they fit */
	.assumed {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-2);
		color: var(--mm-text-2);
		font: var(--text-caption);
	}
	.assumed-term {
		font: var(--text-label);
	}
	.assumptions {
		display: contents;
		list-style: none;
	}
	.assumptions li:not(:last-child)::after {
		content: ' ·';
	}
	.plain {
		display: grid;
		gap: var(--space-1);
		margin: 0;
		padding-inline-start: 0;
		list-style: none;
	}
</style>
