<script lang="ts">
	import { onMount, tick, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { focusFirstError } from '#lib/mm/firstError.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { ApiError, isLimitExceeded, toasts } from '#lib/stores/toast.ts';
	import { timeZone } from '#lib/utils/timeZone.ts';
	import { useUnsavedChangesGuard } from '#lib/utils/unsavedChanges.svelte.ts';
	import {
		createAgent,
		draftAgent,
		getAgentDraft,
		listEventSources,
		listServedSources,
		AgentFieldsError
	} from '#lib/agents/api.ts';
	import { blueprints, type Blueprint } from '#lib/agents/blueprints.ts';
	import {
		draftErrorsFrom,
		draftFromProposal,
		emptyDraft,
		inputFromDraft,
		openForErrors,
		readsUntraced,
		validateDraft,
		type DraftErrors,
		type AgentDraft
	} from '#lib/agents/draft.ts';
	import { guidanceText, redraft, draftRefusal, type DraftAnswer } from '#lib/agents/redraft.ts';
	import type { StepPart } from '#lib/agents/steps.ts';
	import {
		forgetReports,
		runnerSources,
		servedNames,
		type RunnerSource
	} from '#lib/agents/served.ts';
	import { popularTables, type AgentTable } from '#lib/agents/tables.ts';
	import { heldModel, loadModels, noModels } from '#lib/agents/models.ts';
	import { needsSwitchingOn } from '#lib/agents/switching.ts';
	import type {
		EventSource,
		AgentCapabilities,
		AgentDraftProposal,
		AgentDraftQuestion
	} from '#lib/agents/api.ts';
	import ConnectSourceNote from './ConnectSourceNote.svelte';
	import DraftComposer from './DraftComposer.svelte';
	import DraftNotes from './DraftNotes.svelte';
	import ToolResultsNotice from '#components/assistant/ToolResultsNotice.svelte';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import DraftQuestions from './DraftQuestions.svelte';
	import SaveProblem from './SaveProblem.svelte';
	import SwitchOnNote from './SwitchOnNote.svelte';
	import JobFields from './JobFields.svelte';
	import ReadyMadeAgents from './ReadyMadeAgents.svelte';
	import AgentHeadline from './AgentHeadline.svelte';
	import AgentPlan from './AgentPlan.svelte';

	// Making an agent starts with one sentence. The model proposes the whole agent from it, and what matters is on one page to agree to: its name and instructions, what wakes it, what it may use, what it may change with who approves that, and whose access it uses. Everything else has a default under More settings. Changed words draft the agent again, so what is saved always says what its steps show. Ready-made agents and "Set up manually" open the same page without a model.
	let {
		capabilities,
		preset = {},
		blueprintId = '',
		draftId = ''
	}: {
		capabilities: AgentCapabilities;
		/** Starting values, such as words typed on another page. */
		preset?: Partial<AgentDraft>;
		/** A ready-made agent to start from, by id. One this instance cannot offer leaves the start page as it is. */
		blueprintId?: string;
		/** A draft made elsewhere, such as in a chat, to open for review. */
		draftId?: string;
	} = $props();

	type Proposed = Pick<
		AgentDraftProposal,
		'assumptions' | 'questions' | 'dropped' | 'model_warning' | 'runs_on'
	>;

	// A preset that says when is a whole agent already, so it opens on the proposal page
	let phase = $state<'describe' | 'review'>(untrack(() => (preset.when ? 'review' : 'describe')));
	let description = $state(untrack(() => preset.prompt ?? ''));
	let draft = $state<AgentDraft>(untrack(() => ({ ...emptyDraft(), ...preset })));
	let initial = $state(untrack(() => JSON.stringify(inputFromDraft(draft))));
	let proposed = $state<Proposed | null>(null);
	/** The words the steps were built from. A whole agent preset already matches its own words, so creating it is one press rather than a redraft first. */
	let applied = $state(untrack(() => (preset.when ? (preset.prompt ?? '') : '')));
	/** The steps the last Update changed, marked until the next edit. */
	let updated = $state<StepPart[]>([]);
	let drafting = $state(false);
	let draftError = $state('');
	let fellBack = $state(false);
	/** The server's own words on why it could not draft, when it gave any. */
	let fellBackWhy = $state('');
	let openSteps = $state<StepPart[]>([]);
	let more = $state(false);
	let errors = $state<DraftErrors>({});
	let form = $state<HTMLFormElement>();
	let saving = $state(false);
	let error = $state('');
	/** What the server refused that no field here shows. */
	let refused = $state<string[]>([]);
	/** The draft a link named, while it is being read. */
	let opening = $state(untrack(() => !!draftId));
	let draftGone = $state(false);
	let done = false;
	let eventSources = $state<EventSource[] | null>(null);
	let runners = $state<RunnerSource[]>([]);
	/** Each served source's plugin, for logos. */
	let sourcePlugins = $state<Record<string, string>>({});
	/** What the person answered across redrafts, so each redraft keeps the earlier answers. */
	let answers = $state<DraftAnswer[]>([]);
	let runnersLoaded = $state(false);
	let tables = $state<AgentTable[]>([]);
	let tablesLoaded = $state(false);
	let heading = $state<HTMLElement | null>(null);

	let canAct = $derived(!!capabilities.actions);
	// Changed words are drafted again where there is a model to draft with; otherwise they are saved as written
	let canDraft = $derived(!!capabilities.can?.draft.allowed);
	// Someone setting it up themselves chooses the steps too, and a redraft would undo that, so theirs is saved as written
	let byHand = $state(false);
	let redrafts = $derived(canDraft && !byHand);
	let pending = $derived(redrafts && draft.prompt.trim() !== applied.trim());
	// What it reads or changes can be edited once some source's tools run here, or the draft already uses one
	let canEditUses = $derived(canAct && (runners.length > 0 || draft.actions.length > 0));
	let canSetUpAlerts = $derived(!!capabilities.can?.manage_alert_sources.allowed);
	let models = $state(noModels);
	let offers = $derived(blueprints(eventSources ?? [], runners, tables, sourcePlugins));
	let startLoaded = $derived(runnersLoaded && tablesLoaded);
	let needs = $derived(needsSwitchingOn(draft, runners, eventSources));
	// The starter is applied once, when what it is built from has loaded; after that the person's choices stand
	let blueprintApplied = $state(untrack(() => !blueprintId));

	$effect(() => {
		if (blueprintApplied || !startLoaded) return;
		blueprintApplied = true;
		const found = untrack(() => offers.find((b) => b.id === blueprintId));
		if (found) untrack(() => useBlueprint(found));
	});

	let isDirty = $derived(
		phase === 'review'
			? JSON.stringify(inputFromDraft(draft)) !== initial
			: !!description.trim() && description !== (preset.prompt ?? '')
	);
	let questions = $derived<AgentDraftQuestion[]>(proposed?.questions ?? []);
	let assumptions = $derived(proposed?.assumptions ?? []);
	let dropped = $derived(proposed?.dropped ?? []);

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
		if (draftId)
			getAgentDraft(draftId)
				.then((proposal) => review(draftFromProposal(proposal), proposal))
				// Kept for a day and only for whoever asked, so a link that finds nothing leaves the start page
				.catch(() => (draftGone = true))
				.finally(() => (opening = false));
		loadModels().then((found) => (models = found));
		// Ready-made agents about data are written around the tables this person queries most
		popularTables()
			.then((found) => (tables = found))
			.catch(() => {})
			.finally(() => (tablesLoaded = true));
		const sources = listEventSources().catch(() => [] as EventSource[]);
		sources.then((found) => (eventSources = found));
		if (!canAct) {
			sources.finally(() => (runnersLoaded = true));
			return;
		}
		Promise.all([listServedSources().catch(() => null), sources])
			.then(([listed, found]) => {
				const plugins: Record<string, string> = {};
				for (const s of listed ?? []) if (s.plugin) plugins[s.name] = s.plugin;
				for (const s of found)
					if (s.kind === 'plugin' && s.plugin)
						for (const i of s.instances) plugins[i.name] ??= s.plugin;
				sourcePlugins = plugins;
				return runnerSources(servedNames(listed ? listed.map((s) => s.name) : null, found));
			})
			.then((found) => (runners = found))
			.catch(() => {})
			.finally(() => (runnersLoaded = true));
	});

	async function review(
		next: AgentDraft,
		from: Proposed | null,
		openWhen = false,
		themselves = false
	) {
		draft = next;
		initial = JSON.stringify(inputFromDraft(next));
		applied = next.prompt;
		updated = [];
		proposed = from;
		openSteps = openWhen ? ['when'] : [];
		more = false;
		errors = {};
		refused = [];
		error = '';
		byHand = themselves;
		phase = 'review';
		await tick();
		heading?.focus();
	}

	async function makeDraft() {
		const text = description.trim();
		if (drafting) return;
		if (!text) {
			draftError = m.agents_error_prompt_required();
			focusFirstError(form);
			return;
		}
		drafting = true;
		draftError = '';
		try {
			const proposal = await draftAgent({
				description: text,
				guidance: guidanceText(answers) || undefined,
				time_zone: timeZone() || undefined
			});
			fellBack = false;
			await review(draftFromProposal(proposal), proposal);
		} catch (err) {
			// A refusal the person can act on is said where they wrote; anything else leaves them setting it up themselves
			draftError = draftRefusal(err);
			if (!draftError) {
				fellBack = true;
				fellBackWhy = err instanceof ApiError ? err.message : '';
				await setUpYourself();
			}
		} finally {
			drafting = false;
		}
	}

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
			draft = result.draft;
			applied = result.draft.prompt;
			proposed = result.proposal;
			updated = result.updated;
			fellBack = false;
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
		draftError = '';
	}

	/** A new description starts over: earlier answers were to its questions. */
	function startDraft() {
		answers = [];
		makeDraft();
	}

	function setUpYourself() {
		return review({ ...emptyDraft(), prompt: description.trim() }, null, true, true);
	}

	function useBlueprint(blueprint: Blueprint) {
		fellBack = false;
		review({ ...blueprint.draft }, null, !!blueprint.needsWhen);
	}

	// Opens every part with a problem, so the person lands where it is fixed
	function openErrors() {
		const at = openForErrors(errors, draft.actions);
		openSteps = [...new Set([...openSteps, ...at.steps])];
		more ||= at.more;
		focusFirstError(form);
	}

	async function reloadEventSources() {
		eventSources = await listEventSources().catch(() => eventSources);
	}

	async function save() {
		// A second press while one save is under way would create the agent twice, and a draft on its way changes what is saved
		if (saving || drafting) return;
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
		saving = true;
		try {
			const saved = await createAgent(inputFromDraft(draft));
			done = true;
			toasts.success(m.agents_created_toast({ name: saved.name }));
			goto(resolve('/agents/[id]', { id: saved.id }));
		} catch (err) {
			if (err instanceof AgentFieldsError && err.fields.length) {
				({ errors, rest: refused } = draftErrorsFrom(err.fields));
				openErrors();
				return;
			}
			error = err instanceof Error ? err.message : m.agents_error_create();
			if (err instanceof ApiError && isLimitExceeded(err)) toasts.warning(error);
		} finally {
			saving = false;
		}
	}

	function onSubmit(e: Event) {
		e.preventDefault();
		if (phase === 'review') save();
		else if (canDraft) startDraft();
		else setUpYourself();
	}
</script>

<form
	bind:this={form}
	class="flow"
	class:wide={phase === 'describe'}
	novalidate
	onsubmit={onSubmit}
>
	{#if opening}
		<mm-skeleton loading count={6}></mm-skeleton>
	{:else if phase === 'describe'}
		{#if draftGone}
			<mm-callout tone="info" compact heading={m.agents_draft_gone_heading()}>
				{m.agents_draft_gone_body()}
			</mm-callout>
		{/if}
		<DraftComposer
			bind:value={description}
			error={draftError}
			{drafting}
			onsubmit={canDraft ? startDraft : setUpYourself}
			onmanual={canDraft ? setUpYourself : undefined}
		/>

		{#if !startLoaded || !blueprintApplied}
			<mm-skeleton loading count={3}></mm-skeleton>
		{:else}
			<ReadyMadeAgents {offers} onpick={useBlueprint} />
		{/if}
	{:else}
		<header class="overview" tabindex="-1" bind:this={heading}>
			<AgentHeadline bind:draft error={errors.name} />
		</header>

		{#if fellBack}
			<mm-callout tone="warning" compact heading={m.agents_draft_fell_back()}>
				{fellBackWhy || m.agents_draft_fell_back_body()}
			</mm-callout>
		{/if}

		<JobFields
			bind:draft
			bind:applied
			{errors}
			{tables}
			error={draftError}
			updating={drafting}
			onupdate={redrafts ? update : undefined}
			onedit={edited}
		/>
		<DraftQuestions {questions} {drafting} onanswer={answer} />

		<AgentPlan
			bind:draft
			bind:open={openSteps}
			bind:more
			bind:updated
			{errors}
			{runners}
			plugins={sourcePlugins}
			{models}
			defaultModel={proposed?.runs_on?.default ? proposed.runs_on.name : ''}
			sources={eventSources}
			canChangeUses={canEditUses}
			{canSetUpAlerts}
			access={m.agents_access_yours()}
			onsourceschange={reloadEventSources}
		/>
		{#if !canEditUses && canAct}
			<ConnectSourceNote />
		{/if}

		<DraftNotes
			{assumptions}
			dropped={[
				...dropped,
				...(proposed?.model_warning && !heldOn ? [proposed.model_warning] : [])
			]}
		/>
		<div class="mm-visually-hidden" role="status">
			{drafting ? m.agents_redrafting() : ''}
		</div>

		{#if heldOn}<ToolResultsNotice agent={heldOn} returnTo={saveButton} />{/if}
		<SwitchOnNote {needs} />

		<SaveProblem heading={m.agents_error_create()} {error} {refused} {errors} />

		<footer>
			<mm-button
				variant="ghost"
				icon="arrow-back"
				onclick={() => {
					draftError = '';
					phase = 'describe';
				}}
			>
				{m.common_back()}
			</mm-button>
			<mm-button
				bind:this={saveButton}
				type="submit"
				variant={pending ? 'secondary' : 'primary'}
				loading={saving}
				disabled={saving || drafting}
			>
				{pending ? m.agents_review_changes() : m.agents_save_button()}
			</mm-button>
		</footer>
	{/if}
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
	.flow {
		display: grid;
		gap: var(--space-6);
		max-width: 55rem;
	}
	/* The start page keeps the composer as wide as the room the proposal leaves for reading */
	.flow.wide {
		max-width: 64rem;
	}
	.overview:focus {
		outline: none;
	}
	.overview {
		display: grid;
		gap: var(--space-3);
	}
	footer {
		display: flex;
		align-items: center;
		justify-content: space-between;
		flex-wrap: wrap;
		gap: var(--space-3);
		padding-block-start: var(--space-4);
		border-block-start: 1px solid var(--mm-rule);
	}
</style>
