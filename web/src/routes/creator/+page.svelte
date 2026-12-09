<script lang="ts">
	import SessionSurface from '$lib/components/SessionSurface.svelte';
	import type { Presentation } from '$lib/components/presentation';

	let presentation = $state<Presentation>('fiction');
</script>

<svelte:head>
	<title>SemMachina — Creator</title>
</svelte:head>

<SessionSurface {presentation}>
	{#snippet headerControls()}
		<div class="creator-controls">
			<span class="creator-badge">Creator</span>
			<div class="presentation-dial" role="group" aria-label="Presentation">
				<button
					type="button"
					class="presentation-dial__option"
					aria-pressed={presentation === 'fiction'}
					onclick={() => (presentation = 'fiction')}>Fiction</button
				>
				<button
					type="button"
					class="presentation-dial__option"
					aria-pressed={presentation === 'crunch'}
					onclick={() => (presentation = 'crunch')}>Crunch</button
				>
			</div>
		</div>
	{/snippet}
</SessionSurface>

<style>
	.creator-controls {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
	}

	.creator-badge {
		font-size: var(--font-size-xs);
		font-weight: 600;
		letter-spacing: 0.1em;
		text-transform: uppercase;
		color: var(--color-ink-muted);
	}

	.presentation-dial {
		display: inline-flex;
		gap: var(--space-1);
	}

	.presentation-dial__option {
		padding: var(--space-1) var(--space-3);
		font-size: var(--font-size-xs);
	}

	.presentation-dial__option[aria-pressed='true'] {
		background: var(--color-accent);
		border-color: var(--color-accent);
		color: var(--color-accent-ink);
	}
</style>
