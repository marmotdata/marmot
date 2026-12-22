<script module lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { formatAhead, isRefusal, outcomeBadge } from '#lib/agents/format.ts';
	import {
		dayAt,
		expiresLine,
		foundLine,
		formatStamp,
		runAt,
		agentProviders,
		waitingSub
	} from '#lib/agents/rows.ts';
	import { approverNames } from '#lib/agents/tools.ts';
	import type { Agent, AgentProposal, WaitingProposal } from '#lib/agents/api.ts';
	import { CATALOGUE } from '#lib/agents/blueprints.ts';
	import { changeHref } from '#lib/agents/links.ts';

	/** One thing waiting on the viewer: a change to approve or an agent whose last run needs a look. */
	export interface NeedsItem {
		key: string;
		href: string;
		providers: string[];
		what: string;
		sub: string;
		end: string;
		/** Sooner sorts first: when a change expires, or for an agent far in the future so changes lead. */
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
			providers: [p.provider || CATALOGUE],
			what: p.summary,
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
			providers: [p.provider || CATALOGUE],
			what: p.summary,
			sub: parts.join('. '),
			end: expiresLine(p),
			urgency: expiry(p)
		};
	}

	/** An agent whose last run failed or partly ran, or that Marmot paused. */
	export function agentItem(agent: Agent): NeedsItem {
		const last = agent.last_run;
		const what = !agent.enabled
			? m.agents_needs_paused({ name: agent.name })
			: last && outcomeBadge(last).state === 'partial'
				? m.agents_needs_partly({ name: agent.name })
				: isRefusal(last)
					? m.agents_needs_refused({ name: agent.name })
					: m.agents_needs_failed({ name: agent.name });
		return {
			key: `t-${agent.id}`,
			// A paused agent's own page says why and what to do about it; a run's page says what went wrong
			href:
				last && agent.enabled
					? resolve('/agents/[id]/runs/[runId]', { id: agent.id, runId: last.id })
					: resolve('/agents/[id]', { id: agent.id }),
			providers: agentProviders(agent),
			what,
			sub: foundLine(agent),
			end: last ? formatStamp(runAt(last)) : '',
			urgency: LATER
		};
	}

	/** Most urgent first: changes by when they expire, then agents in the order given. */
	export function byUrgency(items: NeedsItem[]): NeedsItem[] {
		return items
			.map((item, index) => ({ item, index }))
			.sort((a, b) => a.item.urgency - b.item.urgency || a.index - b.index)
			.map(({ item }) => item);
	}
</script>

<script lang="ts">
	import { opensRow } from '#lib/agents/rowClick.ts';
	import AgentLogos from './AgentLogos.svelte';
	import ShowMore from './ShowMore.svelte';

	// What waits on the viewer, boxed above everything else on an Agents page: changes to approve and agents whose last run needs a look, most urgent first. Three at a time; See all either opens the rest here or, where a filter shows them better, hands over to it.
	const SHOWN = 3;

	let {
		items,
		total = items.length,
		onseeall
	}: {
		items: NeedsItem[];
		/** Everything waiting, when there are more than the items given. */
		total?: number;
		/** Shows the rest elsewhere; without it, See all opens them here. */
		onseeall?: () => void;
	} = $props();

	let open = $state(false);
	let shown = $derived(open ? items : items.slice(0, SHOWN));
</script>

{#if items.length}
	<div class="needs">
		<mm-panel heading={m.agents_needs_you_heading()} count={total} padding="none">
			<mm-list aria-label={m.agents_needs_you_label()}>
				{#each shown as item (item.key)}
					<mm-list-item href={item.href} secondary={item.sub}>
						<span slot="start"><AgentLogos providers={item.providers} align={false} /></span>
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
		{#if total > SHOWN}
			<ShowMore
				label={open ? m.agents_show_less() : m.agents_see_all({ formatted: String(total) })}
				expanded={open}
				onclick={() => (onseeall ? onseeall() : (open = !open))}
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
