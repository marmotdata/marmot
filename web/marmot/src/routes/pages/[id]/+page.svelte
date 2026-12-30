<script lang="ts">
	import { page } from '$app/state';
	import PageView from '#components/pages/PageView.svelte';
</script>

<!-- A page of its own for each address, so what one asked for never shows under another -->
{#key page.params.id}
	<PageView id={page.params.id ?? ''} />
{/key}
