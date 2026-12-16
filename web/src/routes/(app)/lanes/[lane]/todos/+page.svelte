<script lang="ts">
	import TodoBoard from '#lib/components/TodoBoard.svelte';
	import { t } from '#lib/i18n/index.svelte.ts';
	import { lane } from '#lib/state/lane.svelte.ts';
	import type { PageProps } from './$types';

	let { params }: PageProps = $props();
</script>

<svelte:head>
	<title>{lane.lane?.name ?? 'Lane'} · {t('lane.tabs.todos')} · Lanesh</title>
</svelte:head>

<TodoBoard laneId={params.lane} />
