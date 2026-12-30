<script lang="ts">
	import { page } from '$app/state';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { auth } from '#lib/stores/auth.ts';
	import { m } from '#lib/paraglide/messages.js';
	import QueryWorkspace from '#components/dataquery/QueryWorkspace.svelte';
	import NoAccess from '#components/ui/NoAccess.svelte';

	const canRun = $derived(auth.hasPermission('assets', 'query'));

	// Links from asset pages, the audit log and Home open the workspace on a source and statement
	const initialSource = page.url.searchParams.get('source') ?? '';
	const initialStatement = page.url.searchParams.get('q') ?? '';
	const autoRun = page.url.searchParams.get('run') === '1';

	// The workspace has no page title, so the top bar names it; the no-access page has its own title
	$effect(() => setCrumbs([{ label: m.nav_query() }], { showLoneCrumb: canRun }));
</script>

<svelte:head>
	<title>{m.dataquery_page_title()}</title>
</svelte:head>

{#if canRun}
	<QueryWorkspace {initialSource} {initialStatement} {autoRun} />
{:else}
	<div class="mm-stack" style="--mm-gap: var(--space-5)">
		<mm-page-header heading={m.nav_query()}></mm-page-header>
		<NoAccess
			thing={m.dataquery_no_access_thing()}
			reason={m.dataquery_workspace_denied_analyst()}
		/>
	</div>
{/if}
