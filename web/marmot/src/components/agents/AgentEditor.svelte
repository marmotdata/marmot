<script lang="ts">
	import { onMount, untrack } from 'svelte';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { focusFirstError } from '#lib/mm/firstError.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { ApiError, isLimitExceeded, toasts } from '#lib/stores/toast.ts';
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
		openForErrors,
		readsUntraced,
		validateDraft,
		type DraftErrors,
		type AgentDraft
	} from '#lib/agents/draft.ts';
	import { accessWords, takeoverWords } from '#lib/agents/ownership.ts';
	import {
		forgetReports,
		runnerSources,
		servedNames,
		type RunnerSource
	} from '#lib/agents/served.ts';
	import { heldModel, loadModels, noModels } from '#lib/agents/models.ts';
	import { needsSwitchingOn } from '#lib/agents/switching.ts';
	import { redraft, draftRefusal, type DraftAnswer } from '#lib/agents/redraft.ts';
	import { differences, type StepPart } from '#lib/agents/steps.ts';
	import type {
		EventSource,
		Agent,
		AgentCapabilities,
		AgentDraftProposal
	} from '#lib/agents/api.ts';
	import DraftNotes from './DraftNotes.svelte';
	import ToolResultsNotice from '#components/assistant/ToolResultsNotice.svelte';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import DraftQuestions from './DraftQuestions.svelte';
	import JobFields from './JobFields.svelte';
	import AgentHeadline from './AgentHeadline.svelte';
	import AgentPlan from './AgentPlan.svelte';
	import SaveProblem from './SaveProblem.svelte';
	import SwitchOnNote from './SwitchOnNote.svelte';

	// Editing an agent reads as making one does: its name, its instructions and what matters about it, each changed in place. Changed words draft the steps again from the agent as it stands, so what is saved always says what its steps show.
	let {
		agent,
		capabilities,
		cancelHref,
		toLimit = false
	}: {
		agent: Agent;
		capabilities: AgentCapabilities | null;
		cancelHref: string;
		/** Starts at the monthly limit, for someone who came to raise it. */
		toLimit?: boolean;
	} = $props();

	let draft = $state<AgentDraft>(untrack(() => draftFromAgent(agent)));
	const initial = JSON.stringify(inputFromDraft(untrack(() => draftFromAgent(agent))));
	let openSteps = $state<StepPart[]>([]);
	let more = $state(false);
	/** The words the steps were built from. */
	let applied = $state(untrack(() => draft.prompt));
	/** The steps the last Update changed, marked until the next edit. */
	let updated = $state<StepPart[]>([]);
	/** What saving the last Update would change besides the words, null before one and after the next edit. */
	let differs = $state<string[] | null>(null);
	let proposed = $state<AgentDraftProposal | null>(null);
	let answers = $state<DraftAnswer[]>([]);
	let drafting = $state(false);
	let draftError = $state('');
	let errors = $state<DraftErrors>({});
	let form = $state<HTMLFormElement>();
	let saving = $state(false);
	let error = $state('');
	/** What the server refused that no field here shows. */
	let refused = $state<string[]>([]);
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
	let canDraft = $derived(!!capabilities?.can?.draft.allowed);
	let pending = $derived(canDraft && draft.prompt.trim() !== applied.trim());
	let canSetUpAlerts = $derived(!!capabilities?.can?.manage_alert_sources.allowed);
	let isDirty = $derived(JSON.stringify(inputFromDraft(draft)) !== initial);
	// Said before the save, since afterwards the agent is no longer its present owner's to change
	let takeover = $derived(agent.takeover ? takeoverWords(agent) : '');

	let saveButton = $state<HTMLElement>();
	// Said by the model it is about, before the first run stops on it
	let heldOn = $derived(
		readsUntraced(draft)
			? heldModel(
					models,
					draft.modelConnectionId,
					assistant.toolResultsHeldFrom,
					assistant.agentsHeld
				)
			: undefined
	);

	const unsavedGuard = useUnsavedChangesGuard(() => !done && !saving && isDirty);

	onMount(() => {
		forgetReports();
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

	/** Drafts the agent again from its changed words, starting from the agent as it stands, and marks the steps that changed. */
	async function update() {
		if (drafting || saving) return;
		if (!draft.prompt.trim()) {
			errors = { prompt: m.agents_error_prompt_required() };
			focusFirstError(form);
			return;
		}
		drafting = true;
		draftError = '';
		try {
			const result = await redraft(draft, applied, answers);
			differs = differences(draftFromAgent(agent), result.draft);
			// Nothing here is created from the draft, so it is not named on save
			draft = { ...result.draft, draftId: undefined };
			applied = result.draft.prompt;
			proposed = result.proposal;
			updated = result.updated;
			openSteps = [];
			errors = {};
			refused = [];
			error = '';
		} catch (err) {
			draftError =
				draftRefusal(err) || (err instanceof ApiError && err.message) || m.agents_update_failed();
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
		differs = null;
		draftError = '';
	}

	/** Opens every part with a problem, so none is hidden. */
	function openErrors() {
		const at = openForErrors(errors, draft.actions);
		openSteps = [...new Set([...openSteps, ...at.steps])];
		more ||= at.more;
		focusFirstError(form);
	}

	async function save(e: Event) {
		e.preventDefault();
		// A draft on its way changes what is saved
		if (drafting) return;
		// Words the steps do not show yet are never saved: they are drafted first
		if (pending) {
			update();
			return;
		}
		error = '';
		refused = [];
		errors = validateDraft(draft, capabilities, eventSources, models.defaultId);
		if (Object.keys(errors).length) {
			openErrors();
			return;
		}
		if (takeover) {
			const ok = await MmConfirmDialog.confirm({
				heading: m.agents_takeover_heading({ name: agent.name }),
				body: takeover,
				confirmLabel: m.agents_takeover_confirm(),
				tone: 'default'
			});
			if (!ok) return;
		}
		saving = true;
		try {
			const saved = await updateAgent(agent.id, inputFromDraft(draft));
			done = true;
			toasts.success(m.agents_saved_toast({ name: saved.name }));
			goto(resolve('/agents/[id]', { id: saved.id }));
		} catch (err) {
			if (err instanceof AgentFieldsError && err.fields.length) {
				({ errors, rest: refused } = draftErrorsFrom(err.fields));
				openErrors();
				return;
			}
			error = err instanceof Error ? err.message : m.agents_error_save();
			if (err instanceof ApiError && isLimitExceeded(err)) toasts.warning(error);
		} finally {
			saving = false;
		}
	}
</script>

<form bind:this={form} class="editor" novalidate onsubmit={save}>
	<header class="overview">
		<AgentHeadline bind:draft error={errors.name} />
	</header>

	{#if takeover}
		<mm-callout tone="warning" compact heading={takeover}></mm-callout>
	{/if}

	<JobFields
		bind:draft
		bind:applied
		errors={errorsIn(errors, 'what')}
		error={draftError}
		updating={drafting}
		onupdate={canDraft ? update : undefined}
		onedit={edited}
	/>
	{#if differs}
		<mm-callout
			tone="info"
			compact={!differs.length}
			heading={differs.length ? m.agents_differs_heading() : m.agents_differs_nothing()}
		>
			{#if differs.length}
				<ul class="differs">
					{#each differs as line (line)}<li>{line}</li>{/each}
				</ul>
			{/if}
		</mm-callout>
	{/if}
	<DraftQuestions questions={proposed?.questions ?? []} {drafting} onanswer={answer} />

	<AgentPlan
		bind:draft
		bind:open={openSteps}
		bind:more
		bind:updated
		{errors}
		{runners}
		{plugins}
		{models}
		sources={eventSources}
		{canChangeUses}
		{canSetUpAlerts}
		access={accessWords(agent)}
		{toLimit}
		onsourceschange={async () => {
			eventSources = await listEventSources().catch(() => eventSources);
		}}
	/>

	<DraftNotes
		assumptions={proposed?.assumptions ?? []}
		dropped={[
			...(proposed?.dropped ?? []),
			...(proposed?.model_warning && !heldOn ? [proposed.model_warning] : [])
		]}
	/>
	<div class="mm-visually-hidden" role="status">
		{drafting ? m.agents_redrafting() : ''}
	</div>

	{#if heldOn}<ToolResultsNotice agent={heldOn} returnTo={saveButton} />{/if}
	<SwitchOnNote {needs} />

	<SaveProblem heading={m.agents_error_save()} {error} {refused} {errors} />

	<footer>
		<mm-button variant="ghost" href={cancelHref}>{m.common_cancel()}</mm-button>
		<mm-button
			bind:this={saveButton}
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
	.differs {
		margin: 0;
		padding-inline-start: var(--space-4);
		list-style: disc;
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
