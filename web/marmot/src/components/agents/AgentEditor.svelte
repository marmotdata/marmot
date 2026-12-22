<script lang="ts">
	import { onMount, untrack } from 'svelte';
	import { SvelteSet } from 'svelte/reactivity';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import { ApiError, isLimitExceeded, toasts } from '#lib/stores/toast.ts';
	import { userProfile } from '#lib/stores/user.ts';
	import { useUnsavedChangesGuard } from '#lib/utils/unsavedChanges.svelte.ts';
	import {
		listEventSources,
		listServedSources,
		AgentFieldsError,
		updateAgent
	} from '#lib/agents/api.ts';
	import {
		draftErrorsFrom,
		draftFromAgent,
		errorsIn,
		inputFromDraft,
		partOf,
		validateDraft,
		type DraftErrors,
		type AgentDraft
	} from '#lib/agents/draft.ts';
	import { runAsName } from '#lib/agents/format.ts';
	import {
		forgetReports,
		runnerSources,
		servedNames,
		type RunnerSource
	} from '#lib/agents/served.ts';
	import { isGenericWebhook } from '#lib/agents/events.ts';
	import { loadModels, noModels } from '#lib/agents/models.ts';
	import { needsSwitchingOn } from '#lib/agents/switching.ts';
	import { redraft, type DraftAnswer } from '#lib/agents/redraft.ts';
	import type { StepPart } from '#lib/agents/steps.ts';
	import type {
		EventSource,
		Agent,
		AgentCapabilities,
		AgentDraftProposal
	} from '#lib/agents/api.ts';
	import DraftNotes from './DraftNotes.svelte';
	import JobFields from './JobFields.svelte';
	import AgentHeadline from './AgentHeadline.svelte';
	import AgentSteps from './AgentSteps.svelte';
	import AgentPermissions from './AgentPermissions.svelte';
	import ModelField from './ModelField.svelte';
	import ReportsToField from './ReportsToField.svelte';
	import SwitchOnNote from './SwitchOnNote.svelte';
	import WhenFields from './WhenFields.svelte';

	// Editing an agent reads as making one does: its name, its words, the agent in a sentence and its steps in the order they happen, each changed in place. Changed words draft the steps again from the agent as it stands, so what is saved always says what its steps show.
	let {
		agent,
		capabilities,
		cancelHref,
		preset = {}
	}: {
		agent: Agent;
		capabilities: AgentCapabilities | null;
		cancelHref: string;
		/** Starting values, such as a schedule offered from a one-off agent's page. */
		preset?: Partial<AgentDraft>;
	} = $props();

	let canPickServiceAccount = $derived(holdsAtRoot($myAccess, 'service_accounts:manage'));
	let draft = $state<AgentDraft>(untrack(() => ({ ...draftFromAgent(agent), ...preset })));
	const initial = JSON.stringify(inputFromDraft(untrack(() => draftFromAgent(agent))));
	// A preset opens the part it changes
	const openSteps = new SvelteSet<StepPart>(untrack(() => (preset.when ? ['when'] : [])));
	/** The words the steps were built from. */
	let applied = $state(untrack(() => draft.prompt));
	/** The steps the last Update changed, marked until the next edit. */
	let updated = $state<StepPart[]>([]);
	let proposed = $state<AgentDraftProposal | null>(null);
	let answers = $state<DraftAnswer[]>([]);
	let drafting = $state(false);
	let draftError = $state('');
	let errors = $state<DraftErrors>({});
	let saving = $state(false);
	let error = $state('');
	let done = false;
	let eventSources = $state<EventSource[] | null>(null);
	let runners = $state<RunnerSource[]>([]);
	/** Each served source's plugin, for logos. */
	let plugins = $state<Record<string, string>>({});
	let models = $state(noModels);
	let needs = $derived(needsSwitchingOn(draft, runners, eventSources));

	let canAct = $derived(!!capabilities?.actions);
	let canChangeUses = $derived(canAct || draft.actions.length > 0);
	// Changed words are drafted again where there is a model to draft with; otherwise they are saved as written
	let canDraft = $derived(!!capabilities?.model);
	let pending = $derived(canDraft && draft.prompt.trim() !== applied.trim());
	let canSetUpAlerts = $derived(holdsAtRoot($myAccess, 'tasks:manage') && $myAccess.admin);
	let alertStarted = $derived(
		draft.when === 'event' &&
			(draft.on.kind === 'plugin' || draft.on.kind === 'alert') &&
			!isGenericWebhook(draft.on)
	);
	let isDirty = $derived(JSON.stringify(inputFromDraft(draft)) !== initial);
	let runsAsServiceAccount = $derived(canPickServiceAccount && draft.runAs === 'service_account');
	let owner = $derived(runAsName(agent.run_as));
	// Saving hands the agent to whoever saves it, which is worth a line only when that changes who it runs as
	let reown = $derived.by(() => {
		const runAs = agent.run_as;
		if (runsAsServiceAccount) {
			if (runAs?.type === 'service_account' && runAs.id === draft.serviceAccountId) return '';
			const name = m.agents_reown_chosen_account();
			return owner
				? m.agents_reown_account_instead({ name, owner })
				: m.agents_reown_account({ name });
		}
		const me = $userProfile?.id;
		if (!me || (runAs?.type === 'user' && runAs.id === me)) return '';
		return owner ? m.agents_reown_you_instead({ owner }) : m.agents_reown_you();
	});

	const unsavedGuard = useUnsavedChangesGuard(() => !done && !saving && isDirty);

	onMount(() => {
		forgetReports();
		userProfile.load();
		loadModels().then((found) => (models = found));
		const sources = listEventSources().catch(() => [] as EventSource[]);
		sources.then((found) => (eventSources = found));
		if (canAct || draft.actions.length)
			Promise.all([listServedSources().catch(() => null), sources])
				.then(([listed, found]) => {
					plugins = Object.fromEntries((listed ?? []).map((s) => [s.name, s.plugin]));
					return runnerSources(servedNames(listed?.map((s) => s.name) ?? null, found));
				})
				.then((found) => (runners = found))
				.catch(() => {});
	});

	function toggleStep(part: StepPart) {
		updated = [];
		if (openSteps.has(part)) openSteps.delete(part);
		else openSteps.add(part);
	}

	/** Drafts the agent again from its changed words, starting from the agent as it stands, and marks the steps that changed. */
	async function update() {
		if (drafting || saving) return;
		if (!draft.prompt.trim()) {
			errors = { prompt: m.agents_error_prompt_required() };
			return;
		}
		drafting = true;
		draftError = '';
		try {
			const result = await redraft(draft, answers);
			// Nothing here is created from the draft, so it is not named on save
			draft = { ...result.draft, draftId: undefined };
			applied = result.draft.prompt;
			proposed = result.proposal;
			updated = result.updated;
			openSteps.clear();
			errors = {};
			error = '';
		} catch (err) {
			draftError =
				err instanceof ApiError && (err.status === 400 || err.status === 429)
					? err.message
					: m.agents_update_failed();
		} finally {
			drafting = false;
		}
	}

	function answer(question: string, given: string) {
		answers = [...answers.filter((a) => a.question !== question), { question, answer: given }];
		update();
	}

	/** The marks stay until the person changes something. */
	function edited() {
		updated = [];
		draftError = '';
	}

	/** Opens every part with a problem, so none is hidden. */
	function openErrors() {
		for (const key of Object.keys(errors)) {
			const part = partOf(key);
			if (part === 'when' || part === 'model' || part === 'results') openSteps.add(part);
			else if (part === 'may')
				openSteps.add(
					(draft.actions[Number(key.split('.')[1])]?.risk ?? 1) > 0 ? 'changes' : 'reads'
				);
		}
	}

	async function save(e: Event) {
		e.preventDefault();
		// Words the steps do not show yet are never saved: they are drafted first
		if (pending) {
			update();
			return;
		}
		error = '';
		errors = validateDraft(draft, capabilities, eventSources);
		if (Object.keys(errors).length) {
			openErrors();
			return;
		}
		saving = true;
		try {
			const input = inputFromDraft(draft);
			if (!canPickServiceAccount) delete input.run_as_service_account_id;
			const saved = await updateAgent(agent.id, input);
			done = true;
			toasts.success(m.agents_saved_toast({ name: saved.name }));
			goto(resolve('/agents/[id]', { id: saved.id }));
		} catch (err) {
			const refused = err instanceof AgentFieldsError ? draftErrorsFrom(err.fields) : {};
			if (Object.keys(refused).length) {
				errors = refused;
				openErrors();
				return;
			}
			error =
				err instanceof AgentFieldsError
					? err.fields[0].message
					: err instanceof Error
						? err.message
						: m.agents_error_save();
			if (err instanceof ApiError && isLimitExceeded(err)) toasts.warning(error);
		} finally {
			saving = false;
		}
	}
</script>

<form class="editor" novalidate onsubmit={save}>
	<header class="overview">
		<AgentHeadline bind:draft {plugins} error={errors.name} story={false} />
	</header>

	<JobFields
		bind:draft
		bind:applied
		errors={errorsIn(errors, 'what')}
		error={draftError}
		updating={drafting}
		onupdate={canDraft ? update : undefined}
		onedit={edited}
	/>

	<div class="plan">
		<AgentHeadline {draft} {plugins} title={false} />
		<AgentSteps
			{draft}
			{plugins}
			{alertStarted}
			{canChangeUses}
			open={[...openSteps]}
			ontoggle={toggleStep}
			{models}
			modelWarning={proposed?.model_warning}
			{updated}
		>
			{#snippet editor(part: StepPart)}
				{#if part === 'when'}
					<WhenFields
						bind:draft
						sources={eventSources}
						{canSetUpAlerts}
						errors={errorsIn(errors, 'when')}
						onsourceschange={async () => {
							eventSources = await listEventSources().catch(() => eventSources);
						}}
					/>
				{:else if part === 'model'}
					<ModelField bind:value={draft.modelConnectionId} {models} error={errors.model} />
				{:else}
					{#if part === 'results'}
						<ReportsToField bind:value={draft.reportsTo} error={errors.reportsTo} />
					{/if}
					{#if part !== 'results' || canChangeUses}
						<AgentPermissions
							bind:bindings={draft.actions}
							{runners}
							{plugins}
							{alertStarted}
							errors={errorsIn(errors, 'may')}
							show={part === 'reads' ? 'reads' : 'changes'}
						/>
					{/if}
				{/if}
			{/snippet}
		</AgentSteps>
	</div>

	<DraftNotes
		questions={proposed?.questions ?? []}
		assumptions={proposed?.assumptions ?? []}
		dropped={proposed?.dropped ?? []}
		{drafting}
		onanswer={answer}
	/>
	<div class="mm-visually-hidden" role="status">
		{drafting ? m.agents_redrafting() : ''}
	</div>

	<SwitchOnNote {needs} />

	{#if reown}
		<mm-callout tone="warning" compact heading={reown}></mm-callout>
	{/if}

	{#if error}
		<mm-callout tone="danger" compact heading={m.agents_error_save()}>{error}</mm-callout>
	{:else if Object.keys(errors).length}
		<mm-callout tone="danger" compact>{m.agents_error_fix_fields()}</mm-callout>
	{/if}

	<footer>
		<mm-button variant="ghost" href={cancelHref}>{m.common_cancel()}</mm-button>
		<mm-button
			variant={pending ? 'secondary' : 'primary'}
			type="submit"
			loading={saving}
			disabled={saving || drafting}
		>
			{pending ? m.agents_review_changes() : m.agents_save_button()}
		</mm-button>
	</footer>
</form>

<mm-confirm-dialog
	open={unsavedGuard.showConfirm}
	tone="default"
	heading={m.common_discard_prompt()}
	body={m.agents_unsaved_body()}
	confirm-label={m.common_discard()}
	cancel-label={m.common_keep_editing()}
	onmm-confirm={unsavedGuard.confirmDiscard}
	onmm-close={(e: CustomEvent<{ returnValue?: string }>) => {
		if (e.detail?.returnValue !== 'confirm') unsavedGuard.cancelDiscard();
	}}
></mm-confirm-dialog>

<style>
	.editor {
		display: grid;
		gap: var(--space-6);
		max-width: 55rem;
	}
	.overview {
		display: grid;
		gap: var(--space-3);
	}
	/* The agent in one sentence, then its steps */
	.plan {
		display: grid;
		gap: var(--space-4);
	}
	footer {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2);
		padding-block-start: var(--space-4);
		border-block-start: 1px solid var(--mm-rule);
	}
</style>
