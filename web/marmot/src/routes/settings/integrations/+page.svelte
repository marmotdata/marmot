<script lang="ts">
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import '@marmotdata/elements/disclosure.js';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import {
		createGitHubApp,
		getGitHubApp,
		getGitHubStatus,
		removeGitHubApp,
		saveExistingGitHubApp,
		type GitHubApp,
		type GitHubStatus
	} from '#lib/integrations/github.ts';
	import CommunitySignInApps from '#components/settings/integrations/CommunitySignInApps.svelte';

	const canManage = $derived(holdsAtRoot($myAccess, 'ingestion:manage'));

	let status = $state<GitHubStatus | null>(null);
	let app = $state<GitHubApp | null>(null);
	let loading = $state(true);
	let loadError = $state('');

	let organisation = $state('');
	let creating = $state(false);

	let existing = $state({ app_id: '', client_id: '', client_secret: '', private_key: '' });
	let saving = $state(false);
	let saveError = $state('');
	let removing = $state(false);

	// Opened from a pipeline's form, which waits in the other tab. It is kept over the way to GitHub and back
	const FROM_FORM = 'marmot-github-from-form';
	let fromForm = $state(false);

	async function load() {
		loading = true;
		loadError = '';
		try {
			status = await getGitHubStatus();
			app = status.can_set_up ? await getGitHubApp(m.github_app_load_error()) : null;
		} catch (err) {
			loadError = err instanceof Error ? err.message : m.github_app_load_error();
		} finally {
			loading = false;
		}
	}

	onMount(() => {
		// GitHub sends the browser back here once it has created the App
		const outcome = page.url.searchParams.get('github');
		if (outcome === 'created') toasts.success(m.github_app_created());
		else if (outcome === 'failed') toasts.error(m.github_app_create_failed());
		if (outcome) goto(resolve('/settings/integrations'), { replaceState: true });
		try {
			if (page.url.searchParams.get('from') === 'pipeline') sessionStorage.setItem(FROM_FORM, '1');
			fromForm = sessionStorage.getItem(FROM_FORM) === '1';
		} catch {
			// Private windows may refuse storage, and the page works without it
		}
		load();
	});

	async function create() {
		creating = true;
		try {
			await createGitHubApp(organisation, m.github_app_create_error());
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.github_app_create_error());
			creating = false;
		}
	}

	async function saveExisting() {
		saving = true;
		saveError = '';
		try {
			app = await saveExistingGitHubApp(existing, m.github_app_save_error());
			existing = { app_id: '', client_id: '', client_secret: '', private_key: '' };
			toasts.success(m.github_app_saved());
		} catch (err) {
			saveError = err instanceof Error ? err.message : m.github_app_save_error();
		} finally {
			saving = false;
		}
	}

	async function remove() {
		const ok = await MmConfirmDialog.confirm({
			heading: m.github_app_remove_confirm_heading(),
			body: m.github_app_remove_confirm_body({ name: app?.name ?? '' }),
			confirmLabel: m.github_app_remove(),
			confirmIcon: 'delete',
			tone: 'danger'
		});
		if (!ok) return;
		removing = true;
		try {
			await removeGitHubApp(m.github_app_remove_error());
			toasts.success(m.github_app_removed());
			await load();
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.github_app_remove_error());
		} finally {
			removing = false;
		}
	}

	const onInput = (key: keyof typeof existing) => (e: CustomEvent<{ value: string }>) =>
		(existing[key] = e.detail.value);
</script>

<svelte:head>
	<title>{m.settings_integrations()} · {m.settings_title()}</title>
</svelte:head>

<div class="mm-stack" style="--mm-gap: var(--space-8)">
	<mm-page-header heading={m.settings_integrations()}></mm-page-header>

	{#if loading}
		<mm-skeleton loading count={3}></mm-skeleton>
	{:else if loadError}
		<mm-callout tone="danger" heading={m.github_app_load_error()}>
			{loadError}
			<mm-button slot="actions" size="sm" icon="refresh" onclick={load}>
				{m.common_retry()}
			</mm-button>
		</mm-callout>
	{:else if status}
		<mm-section heading={m.github_app_heading()} description={m.github_app_intro()}>
			{#if !status.can_set_up}
				<mm-callout tone="info" heading={m.github_app_unavailable_heading()}>
					{m.github_app_unavailable_body()}
				</mm-callout>
			{:else if app?.configured}
				<div class="mm-stack" style="--mm-gap: var(--space-5)">
					{#if fromForm}
						<mm-callout tone="info" compact>{m.github_app_back_to_form()}</mm-callout>
					{/if}
					<mm-description-list>
						<mm-description term={m.github_app_term_app()}>
							<a
								class="mm-link"
								href={app.html_url}
								target="_blank"
								rel="external noopener noreferrer"
							>
								{app.name || app.slug}
							</a>
						</mm-description>
						{#if app.owner}
							<mm-description term={m.github_app_term_owner()}>{app.owner}</mm-description>
						{/if}
						<mm-description term={m.github_app_term_app_id()} mono>{app.app_id}</mm-description>
					</mm-description-list>
					{#if canManage}
						<div class="mm-cluster" style="--mm-gap: var(--space-3)">
							<mm-button variant="secondary" href={app.install_url} external>
								{m.github_app_install()}
							</mm-button>
							<mm-button variant="ghost" icon="delete" loading={removing} onclick={remove}>
								{m.github_app_remove()}
							</mm-button>
						</div>
						<p class="mm-caption m-0">{m.github_app_install_hint()}</p>
						<p class="mm-caption m-0">
							{m.github_app_permissions_hint()}
							{#if app.settings_url}
								<a
									class="mm-link"
									href={app.settings_url}
									target="_blank"
									rel="external noopener noreferrer"
								>
									{m.github_app_permissions_link()}
								</a>
							{/if}
						</p>
					{/if}
				</div>
			{:else}
				<div class="mm-stack" style="--mm-gap: var(--space-6)">
					{#if status.kind === 'marmot'}
						<p class="m-0">{m.github_app_marmot_in_use()}</p>
					{/if}
					{#if canManage}
						<div class="mm-stack" style="--mm-gap: var(--space-3)">
							<div class="create-row">
								<mm-text-field
									label={m.github_app_org_label()}
									help={m.github_app_org_help()}
									optional
									mono
									autocomplete="off"
									value={organisation}
									onmm-input={(e: CustomEvent<{ value: string }>) =>
										(organisation = e.detail.value)}
								></mm-text-field>
							</div>
							<div>
								<mm-button variant="primary" loading={creating} onclick={create}>
									<mm-provider-logo slot="icon" provider="github" size={16} decorative
									></mm-provider-logo>
									{m.github_app_create()}
								</mm-button>
							</div>
						</div>

						<mm-disclosure summary={m.github_app_existing_toggle()}>
							<form
								class="mm-stack existing"
								style="--mm-gap: var(--space-4)"
								onsubmit={(e) => {
									e.preventDefault();
									saveExisting();
								}}
							>
								<p class="mm-caption m-0">
									{m.github_app_existing_help({
										url: `${page.url.origin}/api/v1/integrations/github/app/oauth`
									})}
								</p>
								<mm-text-field
									label={m.github_app_existing_id()}
									required
									mono
									autocomplete="off"
									value={existing.app_id}
									onmm-input={onInput('app_id')}
								></mm-text-field>
								<mm-text-field
									label={m.github_app_existing_client_id()}
									required
									mono
									autocomplete="off"
									value={existing.client_id}
									onmm-input={onInput('client_id')}
								></mm-text-field>
								<mm-text-field
									type="password"
									label={m.github_app_existing_client_secret()}
									required
									autocomplete="new-password"
									value={existing.client_secret}
									onmm-input={onInput('client_secret')}
								></mm-text-field>
								<mm-textarea
									label={m.github_app_existing_private_key()}
									help={m.github_app_existing_private_key_help()}
									required
									mono
									rows={4}
									value={existing.private_key}
									onmm-input={onInput('private_key')}
								></mm-textarea>
								{#if saveError}
									<mm-callout tone="danger" compact>{saveError}</mm-callout>
								{/if}
								<div>
									<mm-button type="submit" variant="secondary" loading={saving}>
										{m.github_app_existing_save()}
									</mm-button>
								</div>
							</form>
						</mm-disclosure>
					{:else}
						<p class="mm-caption m-0">{m.github_app_ask_admin()}</p>
					{/if}
				</div>
			{/if}
		</mm-section>
	{/if}

	<CommunitySignInApps />
</div>

<style>
	.create-row,
	.existing {
		max-inline-size: 28rem;
	}
</style>
