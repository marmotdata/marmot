<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { m } from '#lib/paraglide/messages.js';
	import { listStandingRules, withdrawRule, type StandingRule } from '#lib/changes/api.ts';
	import { visible } from '#lib/changes/view.ts';
	import { waitingChanges } from '#lib/changes/waiting.ts';
	import { stillness } from '#lib/changes/still.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import ShowMore from '#components/agents/ShowMore.svelte';

	// What was approved in advance, and what is never done. This is the one place that lists them, and there is nothing here until somebody said one.
	const SHOWN = 3;

	// The button of the next one slides under the pointer once one is ended
	const place = stillness();

	let rules = $state<StandingRule[]>([]);
	let ending = $state('');
	let all = $state(false);
	let list = $state<HTMLElement | null>(null);

	let groups = $derived(
		[
			{ heading: m.changes_rules_allow(), rules: rules.filter((r) => r.mode === 'allow') },
			{ heading: m.changes_rules_deny(), rules: rules.filter((r) => r.mode === 'deny') }
		].filter((g) => g.rules.length)
	);

	async function load() {
		try {
			rules = await listStandingRules();
		} catch {
			// The page above says what is wrong when nothing can be read
		}
	}

	async function end(r: StandingRule) {
		if (ending || !place.still()) return;
		ending = r.id;
		try {
			await withdrawRule(r.id);
			rules = rules.filter((x) => x.id !== r.id);
			place.moved();
			toasts.success(m.changes_rule_ended());
			// The button they pressed is gone, and the next one is the nearest thing to it, or the place where the list was
			await tick();
			(list?.querySelector<HTMLElement>('mm-button') ?? list)?.focus();
		} catch (e) {
			toasts.error(e instanceof Error ? e.message : m.changes_error_failed());
		} finally {
			ending = '';
		}
	}

	onMount(() => {
		void load();
		// Approving is what makes a rule, and it changes how many wait
		return waitingChanges.subscribe(() => void load());
	});
</script>

<div
	class="all"
	class:none={!groups.length}
	role="group"
	aria-label={m.changes_title()}
	tabindex="-1"
	bind:this={list}
>
	{#each groups as group (group.heading)}
		<div class="rules">
			<mm-panel heading={group.heading} count={group.rules.length} padding="none">
				<mm-list aria-label={group.heading}>
					{#each all ? group.rules : group.rules.slice(0, SHOWN) as r (r.id)}
						<mm-list-item>
							<span class="says">{visible(r.says)}</span>
							{#if r.set_by.name}
								<span slot="secondary">
									{(r.mode === 'deny' ? m.changes_rule_set_by : m.changes_rule_by)({
										name: visible(r.set_by.name)
									})}
								</span>
							{/if}
							<mm-button
								slot="end"
								size="sm"
								variant="secondary"
								loading={ending === r.id}
								disabled={!!ending}
								onclick={() => end(r)}
							>
								{r.mode === 'deny' ? m.changes_rule_end_deny() : m.changes_rule_end()}
							</mm-button>
						</mm-list-item>
					{/each}
				</mm-list>
			</mm-panel>
			{#if group.rules.length > SHOWN}
				<ShowMore
					label={all
						? m.agents_show_less()
						: m.agents_see_all({ formatted: String(group.rules.length) })}
					expanded={all}
					onclick={() => (all = !all)}
				/>
			{/if}
		</div>
	{/each}
</div>

<style>
	.all {
		display: grid;
		gap: var(--space-6);
		outline: none;
	}
	/* Takes no room, nor a gap, on the page around it */
	.none {
		position: absolute;
	}
	.rules {
		display: grid;
		gap: var(--space-2);
	}
	.says {
		white-space: normal;
		overflow-wrap: anywhere;
	}
</style>
