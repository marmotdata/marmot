<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber } from '#lib/utils/format.ts';
	import { visible } from '#lib/changes/view.ts';
	import { startEvents, type StartEvent } from '#lib/agents/trigger.ts';
	import type { TriggerDetail } from '#lib/agents/api.ts';
	import LongText from '#components/changes/LongText.svelte';

	// What started a run, folded away: the alerts or events and what each was about. Names and details in it may have been written by anyone, so it is printed as plain text with unseen characters shown, and a payload that was cut says so.
	let { detail }: { detail: TriggerDetail | undefined } = $props();

	const SHOWN = 10;

	let events = $derived(startEvents(detail));
	let shown = $derived(events.slice(0, SHOWN));
	let allOutside = $derived(events.every((e) => e.outside));
	let more = $derived(events.length - shown.length + (detail?.dropped ?? 0));
</script>

{#snippet unchecked()}
	<mm-text variant="caption" tone="secondary" block>{m.agents_start_untrusted()}</mm-text>
{/snippet}

{#snippet one(event: StartEvent)}
	<li>
		<span class="title">{visible(event.title) || m.agents_run_trigger_event()}</span>
		{#if event.outside && !allOutside}{@render unchecked()}{/if}
		{#if event.facts.length}
			<dl>
				{#each event.facts as [name, value], i (i)}
					<div>
						<dt>{visible(name)}</dt>
						<dd><LongText text={value} limit={200} /></dd>
					</div>
				{/each}
			</dl>
		{/if}
		{#if event.detail}<div><LongText text={event.detail} /></div>{/if}
		{#if event.payload}
			<div class="payload">
				<LongText text={event.payload} code />
				{#if event.cut}
					<mm-text variant="caption" tone="secondary" block>{m.agents_payload_cut()}</mm-text>
				{/if}
			</div>
		{/if}
	</li>
{/snippet}

{#if events.length}
	<mm-disclosure summary={m.agents_start_heading()}>
		<div class="mm-stack" style="--mm-gap: var(--space-3)">
			{#if allOutside}{@render unchecked()}{/if}
			<ul class="events" role="list">
				{#each shown as event, i (i)}{@render one(event)}{/each}
			</ul>
			{#if more > 0}
				<mm-text variant="dense" tone="secondary" block>
					{m.agents_start_more({ count: more, formatted: formatNumber(more) })}
				</mm-text>
			{/if}
		</div>
	</mm-disclosure>
{/if}

<style>
	.events {
		display: grid;
		gap: var(--space-4);
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li,
	.payload {
		display: grid;
		gap: var(--space-2);
		min-inline-size: 0;
	}
	.title {
		font: var(--text-body-strong);
		overflow-wrap: anywhere;
	}
	dl {
		display: grid;
		gap: var(--space-1);
		margin: 0;
	}
	dl > div {
		display: grid;
		grid-template-columns: minmax(6rem, 12rem) minmax(0, 1fr);
		gap: var(--space-3);
	}
	dt {
		color: var(--mm-text-2);
		overflow-wrap: anywhere;
	}
	dd {
		margin: 0;
		min-inline-size: 0;
	}
</style>
