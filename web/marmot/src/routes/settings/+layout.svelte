<script lang="ts">
	import type { Snippet } from 'svelte';
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import { resolve } from '$app/paths';
	import { goto } from '$app/navigation';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, loadMyAccess } from '#lib/iam/myAccess.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { mmIcon, setCrumbs } from '#lib/mm/index.ts';
	import {
		canSee,
		searchSettings,
		sectionForPath,
		sectionNoun,
		settingsCrumbs,
		settingsGroups,
		type SettingsItem
	} from '#lib/settings/sections.ts';
	import { settingsAttentionRows } from '#lib/settings/attention.ts';

	let { children }: { children: Snippet } = $props();

	onMount(loadMyAccess);

	// Every section is listed to everyone; one the caller may not use says so in place of its page, which then never asks the server for what it would be refused
	const groups = settingsGroups;
	let path = $derived(page.url.pathname);
	let section = $derived(sectionForPath(path));
	let noAccess = $derived(!!section && $myAccess.checked && !canSee($myAccess, section));
	let current = $derived(path === '/settings' ? 'overview' : (section?.id ?? ''));

	// A section's own index page gets "Settings › Section"; deeper pages (a team, a role) set their own trail
	$effect(() => {
		if (path === '/settings') setCrumbs([{ label: m.settings_title() }]);
		else if (section && path === section.href)
			setCrumbs(settingsCrumbs({ label: section.label() }));
	});

	// Each section counts the attention rows that point into it, from the same check the gear and the Overview read
	function attentionFor(item: SettingsItem): number {
		return $settingsAttentionRows.filter(
			({ href }) => href.split('?')[0] === item.href || href.startsWith(item.href + '/')
		).length;
	}

	// Searching narrows the sub-navigation to matching sections, including the words a label does not say (SSO finds Authentication, tokens find Service accounts)
	let query = $state('');
	let results = $derived(searchSettings(query));

	// Where the menu stands above the page instead of beside it, only its search field and a button show, so the page is what a phone opens on
	let menuOpen = $state(false);

	function open(href: string) {
		query = '';
		menuOpen = false;
		goto(resolve(href as '/settings'));
	}
</script>

{#snippet navItem(id: string, href: string, icon: string, label: string, count: number)}
	<mm-list-item
		href={resolve(href as '/settings')}
		selected={current === id}
		onclick={() => (menuOpen = false)}
	>
		<mm-icon slot="start" name={icon}></mm-icon>{label}
		{#if count > 0}
			<mm-count slot="end" value={count} label={m.settings_nav_attention_label({ count })}
			></mm-count>
		{/if}
	</mm-list-item>
{/snippet}

<div class="mm-split mm-split--sidebar" class:beside-assistant={assistant.open}>
	<nav aria-label={m.settings_nav_aria()} class="settings-nav mm-stack">
		<div class="find">
			<mm-search-field
				label={m.settings_search_placeholder()}
				hide-label
				placeholder={m.settings_search_placeholder()}
				shortcut="/"
				global-shortcut
				value={query}
				onmm-input={(e: CustomEvent<{ value: string }>) => (query = e.detail.value)}
				onmm-search={(e: CustomEvent<{ value: string }>) => {
					e.preventDefault();
					if (results[0]) open(results[0].href);
				}}
			></mm-search-field>
			<mm-button
				class="all"
				variant="secondary"
				icon={menuOpen ? 'expand-less' : 'expand-more'}
				expanded={menuOpen ? 'true' : 'false'}
				onclick={() => (menuOpen = !menuOpen)}
			>
				{m.settings_nav_all()}
			</mm-button>
		</div>

		{#if query.trim()}
			{#if results.length > 0}
				<mm-list dense aria-label={m.settings_search_results_aria()}>
					{#each results as result (result.href)}
						<mm-list-item href={resolve(result.href as '/settings')} secondary={result.group}>
							<mm-icon slot="start" name={mmIcon(result.icon)}></mm-icon>{result.label}
						</mm-list-item>
					{/each}
				</mm-list>
			{:else}
				<p class="mm-caption m-0 px-mm-space-4" role="status">{m.settings_search_empty()}</p>
			{/if}
		{:else}
			<div class="menu mm-stack" class:open={menuOpen}>
				<mm-list dense>
					{@render navItem('overview', '/settings', 'tune', m.settings_overview(), 0)}
				</mm-list>
				{#each groups as group (group.id)}
					<div class="mm-stack" style="--mm-gap: var(--space-1)">
						<p class="mm-label m-0 px-mm-space-4" id="settings-nav-{group.id}">{group.label()}</p>
						<mm-list dense aria-labelledby="settings-nav-{group.id}">
							{#each group.items as item (item.id)}
								{@render navItem(
									item.id,
									item.href,
									mmIcon(item.icon),
									item.label(),
									attentionFor(item)
								)}
							{/each}
						</mm-list>
					</div>
				{/each}
			</div>
		{/if}
	</nav>

	<div class="mm-stack min-w-0">
		{#if section && noAccess}
			<mm-page-header heading={section.label()}></mm-page-header>
			<NoAccess thing={sectionNoun(section)} />
		{:else if !section || $myAccess.checked}
			{@render children()}
		{/if}
	</div>
</div>

<style>
	.settings-nav,
	.menu {
		--mm-gap: var(--space-5);
	}
	.find {
		display: flex;
		gap: var(--space-2);
	}
	.find mm-search-field {
		flex: 1;
		min-width: 0;
	}
	.all {
		display: none;
		flex: none;
	}
	@media (max-width: 960px) {
		.all {
			display: inline-flex;
		}
		.menu:not(.open) {
			display: none;
		}
	}
	/* Sticky keeps the sub-navigation beside long tables. At 960px the split stacks, where a sticky nav would lie over the page as it scrolls */
	@media (min-width: 961px) {
		.settings-nav {
			position: sticky;
			top: 0;
		}
	}
	/* Beside the open Ask Marmot panel a window narrower than 1280px leaves the page under 300px next to the sub-navigation, so the split stacks as it does at 960px */
	@media (max-width: 1279px) {
		.beside-assistant {
			grid-template-columns: minmax(0, 1fr);
		}
		.beside-assistant > .settings-nav {
			position: static;
		}
		.beside-assistant .all {
			display: inline-flex;
		}
		.beside-assistant .menu:not(.open) {
			display: none;
		}
	}
</style>
