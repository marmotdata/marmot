<script module lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { formatAhead } from '#lib/agents/format.ts';
	import { dayAt, expiresLine, waitingSub } from '#lib/agents/rows.ts';
	import { approverNames } from '#lib/agents/tools.ts';
	import type { AgentProposal, WaitingProposal } from '#lib/agents/api.ts';
	import { changeHref } from '#lib/agents/links.ts';
	import { visible } from '#lib/changes/view.ts';

	/** A change waiting for approval. */
	export interface NeedsItem {
		key: string;
		href: string;
		what: string;
		sub: string;
		end: string;
		/** Sooner sorts first: when a change expires. */
		urgency: number;
	}

	const LATER = Number.MAX_SAFE_INTEGER;

	function expiry(p: { expires_at: string; approval_expires_at?: string }): number {
		const t = new Date(p.approval_expires_at || p.expires_at).getTime();
		return Number.isNaN(t) ? LATER - 1 : t;
	}

	/** A change waiting for the viewer, from the Agents overview. */
	export function waitingItem(p: WaitingProposal): NeedsItem {
		return {
			key: `p-${p.id}`,
			href: changeHref(p.id),
			what: visible(p.summary),
			sub: waitingSub(p),
			end: m.agents_expires_when({ when: formatAhead(p.expires_at) }),
			urgency: expiry(p)
		};
	}

	/** A change an agent or one of its runs proposed, on that agent's or run's page. */
	export function proposalItem(p: AgentProposal, from: 'agent' | 'run'): NeedsItem {
		const parts: string[] = [];
		if (from === 'agent') parts.push(m.agents_needs_from_run({ when: dayAt(p.proposed_at) }));
		if (p.approvals_required > 1)
			parts.push(m.agents_approvals_of({ have: p.approvals.length, need: p.approvals_required }));
		else if (p.approvers?.length)
			parts.push(m.agents_waiting_on_names({ names: approverNames(p.approvers) }));
		return {
			key: `p-${p.id}`,
			href: changeHref(p.id),
			what: visible(p.summary),
			sub: parts.join('. '),
			end: expiresLine(p),
			urgency: expiry(p)
		};
	}

	/** Most urgent first, by when they expire. */
	export function byUrgency(items: NeedsItem[]): NeedsItem[] {
		return items
			.map((item, index) => ({ item, index }))
			.sort((a, b) => a.item.urgency - b.item.urgency || a.index - b.index)
			.map(({ item }) => item);
	}
</script>

<script lang="ts">
	import { opensRow } from '#lib/agents/rowClick.ts';
	import ShowMore from './ShowMore.svelte';

	// The changes waiting for approval, above everything else on an Agents page, most urgent first. Three at a time; See all opens the rest here. Each opens the change's own page, where it is decided.
	const SHOWN = 3;

	let { items }: { items: NeedsItem[] } = $props();

	let open = $state(false);
	let shown = $derived(open ? items : items.slice(0, SHOWN));
</script>

{#if items.length}
	<div class="needs">
		<mm-panel heading={m.agents_needs_you_heading()} count={items.length} padding="none">
			<mm-list aria-label={m.agents_needs_you_label()}>
				{#each shown as item (item.key)}
					<mm-list-item href={item.href} secondary={item.sub}>
						<mm-icon slot="start" name="rule" size={20} aria-hidden="true"></mm-icon>
						{item.what}
						{#if item.end}
							<mm-text slot="end" variant="dense" tone="secondary" numeric use:opensRow>
								{item.end}
							</mm-text>
						{/if}
					</mm-list-item>
				{/each}
			</mm-list>
		</mm-panel>
		{#if items.length > SHOWN}
			<ShowMore
				label={open ? m.agents_show_less() : m.agents_see_all({ formatted: String(items.length) })}
				expanded={open}
				onclick={() => (open = !open)}
			/>
		{/if}
	</div>
{/if}

<style>
	.needs {
		display: grid;
		gap: var(--space-2);
	}
</style>
