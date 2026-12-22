<script lang="ts">
	import '@marmotdata/elements/button.js';
	// "Show more" folds content open in place, so it is a text button that reports its state rather than a link
	let { label, expanded, onclick }: { label: string; expanded: boolean; onclick: () => void } =
		$props();
</script>

<mm-button variant="text" size="sm" class="more" expanded={expanded ? 'true' : 'false'} {onclick}>
	{label}
</mm-button>

<style>
	.more {
		justify-self: start;
		align-self: flex-start;
	}
</style>
