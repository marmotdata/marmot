<script lang="ts">
	import '@marmotdata/elements/code-sample.js';
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber } from '#lib/utils/format.ts';
	import { formatRunDuration } from '#components/runs/pipeline.ts';
	import { queryAuditHref } from '#lib/agents/links.ts';
	import { messageBlocks } from '#lib/agents/message.ts';
	import type { RunStep } from '#lib/agents/api.ts';

	// What the agent did, in order, as a transcript. The words in a step come from the model or from data it read, so they are printed as text only.
	let {
		steps,
		folded = false,
		onunfold
	}: {
		steps: RunStep[];
		/** Shows the first few and last few steps, with the rest behind a button. */
		folded?: boolean;
		onunfold?: () => void;
	} = $props();

	const HEAD = 3;
	const TAIL = 5;

	// The steps shown, with null where the fold sits
	let shown = $derived<(RunStep | null)[]>(
		folded && steps.length > HEAD + TAIL + 1
			? [...steps.slice(0, HEAD), null, ...steps.slice(-TAIL)]
			: steps
	);
	let hidden = $derived(steps.length - HEAD - TAIL);

	// The statement of a query step, when the input carries one
	function statement(step: RunStep): string {
		const value = step.input?.statement;
		return typeof value === 'string' ? value : '';
	}

	function inputJson(step: RunStep): string {
		if (!step.input || Object.keys(step.input).length === 0) return '';
		try {
			return JSON.stringify(step.input, null, 2);
		} catch {
			return '';
		}
	}

	// A result Marmot refused is told in its terms to the model; those stay inside the step, and its line says what happened
	function line(step: RunStep): string {
		return step.tool === 'submit_result' && step.status === 'rejected'
			? m.agents_step_result_refused()
			: step.summary;
	}

	function statusWord(step: RunStep): string {
		if (step.tool === 'submit_result' && step.status === 'rejected')
			return m.agents_step_status_sent_back();
		if (step.status === 'error') return m.agents_step_status_error();
		if (step.status === 'denied') return m.agents_step_status_denied();
		if (step.status === 'rejected') return m.agents_step_status_rejected();
		return '';
	}
</script>

{#each shown as step, index (step ? step.seq : `fold-${index}`)}
	{#if step === null}
		<div class="fold">
			<mm-button variant="text" size="sm" expanded="false" onclick={() => onunfold?.()}>
				{m.agents_more_steps({ count: hidden, formatted: formatNumber(hidden) })}
			</mm-button>
		</div>
	{:else if step.kind === 'message'}
		<!-- What the agent wrote between tool calls is its working, not the answer: quieter than the result, labelled and set off by a rule so it never reads as part of the page -->
		<div class="message">
			<span class="message-label">{m.agents_step_message_label()}</span>
			{#each messageBlocks(step.summary) as block, index (index)}
				{#if block.kind === 'code'}
					<mm-code-sample
						language={block.language || undefined}
						wrap
						label={m.agents_step_code_label({ n: step.seq })}
						code={block.code}
					></mm-code-sample>
				{:else}
					<p>
						{#each block.parts as part, partIndex (partIndex)}
							{#if part.code}<code>{part.text}</code>{:else if part.strong}<strong>
									{part.text}
								</strong>{:else}{part.text}{/if}
						{/each}
					</p>
				{/if}
			{/each}
		</div>
	{:else if step.kind === 'note'}
		<p class="note">{step.summary}</p>
	{:else}
		{@const sql = statement(step)}
		{@const json = sql ? '' : inputJson(step)}
		{@const href = queryAuditHref(step.query_id)}
		{@const word = statusWord(step)}
		<details class="tool" class:bad={step.status !== 'ok'}>
			<summary>
				<span class="name">{step.tool ?? m.agents_step_tool()}</span>
				<span class="summary">{line(step)}</span>
				{#if word}
					<span class="word">{word}</span>
				{/if}
				<span class="time">{step.duration_ms ? formatRunDuration(step.duration_ms) : ''}</span>
			</summary>
			<div class="input">
				{#if word}
					<!-- Why the call was refused or failed, in full: the line above is cut to one row -->
					<p class="feedback">{step.summary}</p>
				{/if}
				{#if sql}
					<mm-code-sample
						language="sql"
						wrap
						label={m.agents_step_query_label({ n: step.seq })}
						code={sql}
					></mm-code-sample>
				{:else if json}
					<mm-code-sample
						language="json"
						wrap
						label={m.agents_step_input_label({ n: step.seq })}
						code={json}
					></mm-code-sample>
				{:else if !word && !step.output}
					<mm-text variant="caption" tone="secondary">{m.agents_step_no_input()}</mm-text>
				{/if}
				{#if step.output}
					<!-- What an observation returned comes from the watched system itself, so it is printed as plain text and marked as unchecked -->
					<div class="output">
						<span class="untrusted">{m.agents_step_output_untrusted()}</span>
						<pre>{step.output}</pre>
					</div>
				{/if}
				{#if href}
					<mm-link muted {href}>{m.agents_open_audit()}</mm-link>
				{/if}
			</div>
		</details>
	{/if}
{/each}

<style>
	.fold {
		padding-block: var(--space-1);
	}
	.message {
		display: grid;
		gap: var(--space-2);
		margin: var(--space-2) 0;
		padding-inline-start: var(--space-3);
		border-inline-start: 2px solid var(--mm-rule);
		max-width: 72ch;
		color: var(--mm-text-2);
		font: var(--text-dense);
	}
	.message-label {
		color: var(--mm-text-3);
		font: var(--text-caption);
	}
	.message > p {
		margin: 0;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	/* Inline code is something to copy, so it takes mono on the sunken ground the system gives inline code */
	.message code {
		padding: 0 var(--space-1);
		border-radius: var(--radius-sm);
		background: var(--mm-sunken);
		font: var(--text-mono);
	}
	.note {
		margin: var(--space-1) 0;
		color: var(--mm-text-2);
		font: var(--text-caption);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	.tool > summary {
		display: grid;
		grid-template-columns: auto minmax(0, 1fr) auto auto;
		align-items: baseline;
		gap: var(--space-3);
		padding: var(--space-1) var(--space-2);
		margin-inline: calc(-1 * var(--space-2));
		border-radius: var(--radius-sm);
		cursor: pointer;
		list-style: none;
		font: var(--text-dense);
	}
	.tool > summary::-webkit-details-marker {
		display: none;
	}
	.tool > summary:hover {
		background: var(--mm-sunken);
	}
	.tool > summary:focus-visible {
		outline: var(--mm-focus-ring-width, 2px) solid var(--mm-text);
		outline-offset: var(--mm-focus-ring-offset, 2px);
	}
	.name {
		font: var(--text-mono-dense);
		color: var(--mm-text-2);
	}
	.name::before {
		content: '\25B8';
		display: inline-block;
		width: var(--space-5);
		color: var(--mm-text-2);
	}
	.tool[open] .name::before {
		content: '\25BE';
	}
	.summary {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.word {
		color: var(--mm-danger);
		font-weight: 600;
	}
	.bad .name {
		color: var(--mm-danger);
	}
	.feedback {
		margin: 0;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		font: var(--text-dense);
	}
	.time {
		color: var(--mm-text-2);
		font-variant-numeric: tabular-nums;
	}
	.input {
		display: grid;
		gap: var(--space-2);
		justify-items: start;
		padding: var(--space-2) 0 var(--space-3) var(--space-5);
	}
	.input > mm-code-sample,
	.output {
		justify-self: stretch;
	}
	.output {
		display: grid;
		gap: var(--space-1);
	}
	.untrusted {
		color: var(--mm-warning-text);
		font: var(--text-caption);
		font-weight: 600;
	}
	.output > pre {
		margin: 0;
		max-height: 20rem;
		overflow: auto;
		padding: var(--space-2) var(--space-3);
		border: 1px solid var(--mm-rule);
		border-radius: var(--radius-sm);
		background: var(--mm-sunken);
		font: var(--text-mono-dense);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
</style>
