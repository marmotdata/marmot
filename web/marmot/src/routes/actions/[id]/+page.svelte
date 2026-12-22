<script lang="ts">
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import ChangeView from '#components/changes/ChangeView.svelte';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { m } from '#lib/paraglide/messages.js';

	let id = $derived(page.params.id ?? '');
	let title = $state('');

	$effect(() => {
		setCrumbs([
			{ label: m.changes_title(), href: resolve('/actions') },
			{ label: title || m.changes_one() }
		]);
	});
</script>

<!-- An undo leads to another change on the same route, which starts afresh -->
{#key id}
	<ChangeView {id} ontitle={(t) => (title = t)} />
{/key}
