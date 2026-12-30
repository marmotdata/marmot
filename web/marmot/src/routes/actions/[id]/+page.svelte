<script lang="ts">
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import ChangeView from '#components/changes/ChangeView.svelte';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { m } from '#lib/paraglide/messages.js';

	let id = $derived(page.params.id ?? '');
	// Kept with the change it names, so the next one never goes by it while it loads
	let named = $state({ id: '', title: '' });
	let title = $derived(named.id === id ? named.title : '');

	$effect(() => {
		setCrumbs([
			{ label: m.changes_title(), href: resolve('/actions') },
			{ label: title || m.changes_one() }
		]);
	});
</script>

<!-- An undo leads to another change on the same route, which starts afresh -->
{#key id}
	<ChangeView {id} opened={!!page.state.opened} ontitle={(title) => (named = { id, title })} />
{/key}
