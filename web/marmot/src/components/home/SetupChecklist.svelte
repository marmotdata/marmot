<script lang="ts" module>
	export type SetupStep = 'source' | 'agent' | 'query' | 'context' | 'team';
</script>

<script lang="ts">
	import '@marmotdata/elements/progress.js';
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { skippedSteps } from '#lib/stores/setup.svelte.ts';

	interface Props {
		done: Record<SetupStep, boolean>;
		onConnectAgent: () => void;
		onHide: () => void;
		onRemove: () => void;
		canManageIngestion: boolean;
		// What Marmot found and nobody has connected, in one line
		found?: string;
		canQuery: boolean;
		isAdmin: boolean;
		// Off where something else on the page holds its one primary action, so the next step is not a second one
		emphasiseNext?: boolean;
	}

	let {
		done,
		onConnectAgent,
		onHide,
		onRemove,
		canManageIngestion,
		found = '',
		canQuery,
		isAdmin,
		emphasiseNext = true
	}: Props = $props();

	interface StepView {
		id: SetupStep;
		title: string;
		todo: string;
		done: string;
		icon: string;
		action: string;
		// A route, or undefined when the step opens the connect drawer or the viewer may not do it
		href?: string;
		allowed: boolean;
	}

	let steps = $derived<StepView[]>([
		{
			id: 'source',
			title: m.home_step_source_title(),
			todo: m.home_step_source_todo(),
			done: m.home_step_source_done(),
			icon: 'database',
			action: m.home_step_source_action(),
			href: resolve('/pipelines/new'),
			allowed: canManageIngestion
		},
		{
			id: 'agent',
			title: m.home_step_agent_title(),
			todo: m.home_step_agent_todo(),
			done: m.home_step_agent_done(),
			icon: 'smart-toy',
			action: m.home_step_agent_action(),
			allowed: true
		},
		{
			id: 'query',
			title: m.home_step_query_title(),
			todo: m.home_step_query_todo(),
			done: m.home_step_query_done(),
			icon: 'terminal',
			action: m.home_step_query_action(),
			href: resolve('/query'),
			allowed: canQuery
		},
		{
			id: 'context',
			title: m.home_step_context_title(),
			todo: m.home_step_context_todo(),
			done: m.home_step_context_done(),
			icon: 'menu-book',
			action: m.home_step_context_glossary(),
			href: resolve('/glossary/[[id]]', {}),
			allowed: true
		},
		{
			id: 'team',
			title: m.home_step_team_title(),
			todo: m.home_step_team_todo(),
			done: m.home_step_team_done(),
			icon: 'person-add',
			action: m.home_step_team_action(),
			href: resolve('/settings/members'),
			allowed: isAdmin
		}
	]);

	// Skipped optional steps count as settled so the checklist stops asking about things the team does not use
	let settled = (id: SetupStep) => done[id] || skippedSteps.steps.includes(id);
	let completed = $derived(steps.filter((s) => settled(s.id)).length);
	let next = $derived(emphasiseNext ? (steps.find((s) => !settled(s.id))?.id ?? null) : null);

	function onPanelMenu(e: CustomEvent<{ value: string }>) {
		if (e.detail.value === 'remove') onRemove();
	}
</script>

<mm-panel heading={m.home_setup_heading()} icon="checklist">
	<mm-button slot="actions" variant="ghost" size="sm" onclick={onHide}>
		{m.home_setup_hide()}
	</mm-button>
	<mm-menu-button
		slot="actions"
		variant="ghost"
		size="sm"
		icon="more-horiz"
		icon-only
		label={m.home_setup_more()}
	>
		<mm-menu onmm-select={onPanelMenu}>
			<mm-menu-item value="remove" icon="visibility-off">{m.home_setup_remove()}</mm-menu-item>
		</mm-menu>
	</mm-menu-button>
	<div class="px-mm-space-4 pb-mm-space-2 pt-mm-space-3">
		<mm-progress
			label={m.home_setup_progress_label()}
			value={completed}
			max={steps.length}
			unit={m.home_setup_progress_unit()}
		></mm-progress>
	</div>
	<mm-list>
		{#each steps as s (s.id)}
			{@const isDone = done[s.id]}
			{@const isSkipped = !isDone && skippedSteps.steps.includes(s.id)}
			{@const more = s.id === 'source' && !isSkipped ? found : ''}
			<mm-list-item
				secondary={more ||
					(isDone
						? s.done
						: isSkipped
							? m.home_setup_skipped()
							: s.allowed
								? s.todo
								: m.common_no_access_body())}
			>
				<mm-icon
					slot="start"
					name={isDone ? 'check-circle' : s.icon}
					size="20"
					label={isDone ? m.home_setup_done() : m.home_setup_todo()}
				></mm-icon>
				{s.title}
				{#if isDone && more}
					<mm-button slot="end" size="sm" variant="secondary" href={s.href}>{s.action}</mm-button>
				{:else if isDone}
					<mm-text slot="end" variant="caption" tone="secondary">{m.home_setup_done()}</mm-text>
				{:else}
					<span slot="end" class="mm-cluster" style="--mm-gap: var(--space-1); flex-wrap: nowrap">
						{#if s.allowed && !isSkipped}
							{#if s.href}
								<mm-button
									size="sm"
									variant={s.id === next ? 'primary' : 'secondary'}
									href={s.href}
								>
									{s.action}
								</mm-button>
							{:else}
								<mm-button
									size="sm"
									variant={s.id === next ? 'primary' : 'secondary'}
									onclick={onConnectAgent}
								>
									{s.action}
								</mm-button>
							{/if}
						{:else if !isSkipped}
							<!-- A step the viewer may not do keeps its button, disabled, so they can see what an admin would do -->
							<span id="setup-step-{s.id}">
								<mm-button size="sm" variant="secondary" disabled>{s.action}</mm-button>
							</span>
							<mm-tooltip for="setup-step-{s.id}">{m.common_no_access_tooltip()}</mm-tooltip>
						{/if}
						<mm-menu-button
							variant="ghost"
							size="sm"
							icon="more-horiz"
							icon-only
							label={m.home_setup_step_more({ step: s.title })}
						>
							<mm-menu onmm-select={() => skippedSteps.toggle(s.id)}>
								<mm-menu-item value="skip">
									{isSkipped ? m.home_setup_unskip() : m.home_setup_skip()}
								</mm-menu-item>
							</mm-menu>
						</mm-menu-button>
					</span>
				{/if}
			</mm-list-item>
		{/each}
	</mm-list>
</mm-panel>
