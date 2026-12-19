<script lang="ts">
	import Callout from '#lib/components/Callout.svelte';
	import { bytes } from '#lib/format.ts';
	import { t } from '#lib/i18n/index.svelte.ts';

	let {
		value = $bindable<string>(),
		maxBytes,
		ariaLabel,
		saving,
		error,
		stale = null,
		onsave,
		oncancel,
		onuseLatest,
		onsaveAnyway
	}: {
		value: string;
		maxBytes: number;
		ariaLabel: string;
		saving: boolean;
		error: string;
		stale?: { revision: number; updated_by_name: string } | null;
		onsave: () => void;
		oncancel: () => void;
		onuseLatest: () => void;
		onsaveAnyway: () => void;
	} = $props();

	const draftSize = $derived(new TextEncoder().encode(value).length);

	function onEditorKey(e: KeyboardEvent) {
		if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
			e.preventDefault();
			if (saving) return;
			onsave();
		}
	}
</script>

{#if stale}
	<Callout tone="warn">
		<p>
			{t('project.stale', { who: stale.updated_by_name, n: stale.revision })}
		</p>
		<div class="stale-actions">
			<button type="button" class="btn btn-sm" onclick={onuseLatest}>
				{t('project.useLatest')}
			</button>
			<button type="button" class="btn btn-sm" disabled={saving} onclick={onsaveAnyway}>
				{t('project.saveAnyway')}
			</button>
		</div>
	</Callout>
{/if}
<div class="editor card">
	<!-- svelte-ignore a11y_autofocus -->
	<textarea
		class="mono"
		bind:value
		onkeydown={onEditorKey}
		spellcheck="false"
		aria-label={ariaLabel}
		autofocus></textarea>
	<div class="editor-bar">
		<span class={['size tnum', draftSize > maxBytes && 'over']}>
			Markdown · {t('project.contextSize', {
				size: bytes(draftSize),
				limit: bytes(maxBytes)
			})}
		</span>
		{#if error}<span class="error-text">{error}</span>{/if}
		<div class="editor-actions">
			<button type="button" class="btn" onclick={oncancel}>
				{t('common.cancel')}
			</button>
			<button
				type="button"
				class="btn btn-primary"
				disabled={saving}
				title="⌘/Ctrl + Enter"
				onclick={onsave}
			>
				{saving ? t('common.saving') : t('common.save')}
			</button>
		</div>
	</div>
</div>

<style>
	.editor {
		display: grid;
		overflow: hidden;
	}
	.editor textarea {
		min-height: 420px;
		field-sizing: content;
		max-height: 75vh;
		padding: 18px 20px;
		border: 0;
		resize: vertical;
		background: transparent;
		color: var(--fg);
		font-size: var(--text-sm);
		line-height: 1.65;
	}
	.editor textarea:focus {
		outline: none;
	}
	.editor:focus-within {
		box-shadow:
			0 0 0 1px var(--border-strong),
			0 0 0 3px var(--focus-ring, transparent);
	}
	.editor-bar {
		display: flex;
		align-items: center;
		gap: 12px;
		padding: 10px 12px 10px 20px;
		border-top: 1px solid var(--border);
		background: var(--surface-2);
	}
	.size {
		font-size: var(--text-xs);
		color: var(--fg-3);
	}
	.size.over {
		color: var(--red);
	}
	.editor-actions {
		margin-left: auto;
		display: flex;
		gap: 8px;
	}
	.stale-actions {
		display: flex;
		gap: 8px;
		margin-top: 8px;
	}
</style>
