<script lang="ts">
	import { untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { api } from '#lib/api.ts';
	import { copyText } from '#lib/clipboard.ts';
	import Badge from '#lib/components/Badge.svelte';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import ErrorState from '#lib/components/ErrorState.svelte';
	import Icon, { type IconName } from '#lib/components/Icon.svelte';
	import Pager from '#lib/components/Pager.svelte';
	import RelTime from '#lib/components/RelTime.svelte';
	import Rich from '#lib/components/Rich.svelte';
	import Segmented from '#lib/components/Segmented.svelte';
	import { errorMessage } from '#lib/format.ts';
	import { t, tn, type MessageKey } from '#lib/i18n/index.svelte.ts';
	import { lane } from '#lib/state/lane.svelte.ts';
	import { poll } from '#lib/state/poll.ts';
	import { toasts } from '#lib/state/toasts.svelte.ts';
	import {
		applyTodoFilters,
		clearTodoFiltersUrl,
		hasActiveTodoFilters,
		lastTodoPage,
		parseTodoFilters,
		parseTodoPriority,
		parseTodoSort,
		showRowStatusBadge,
		type TodoBoardFilters,
		type TodoStatusView
	} from '#lib/todoFilters.ts';
	import { agentPrompt } from '#lib/todos.ts';
	import type { Todo, TodoPriority, TodoStatus } from '#lib/types.ts';

	let {
		laneId,
		projectId = '',
		projectName = ''
	}: {
		laneId: string;
		/** When set, scopes the board and quick-add to a single project. */
		projectId?: string;
		projectName?: string;
	} = $props();

	const PAGE_SIZE = 20;

	const scopedToProject = $derived(Boolean(projectId));
	const filters = $derived(parseTodoFilters(page.url.searchParams, { scopedToProject }));
	let searchDraft = $state('');
	let searchTimer: ReturnType<typeof setTimeout> | undefined;
	let lastScope = '';
	let lastSubmittedQ: string | undefined;

	let items = $state.raw<Todo[] | null>(null);
	let total = $state(0);
	let error = $state.raw<unknown>(null);
	let busy = $state(false);
	let busyIds = $state.raw<Record<string, boolean>>({});

	let newTitle = $state('');
	let newProject = $derived(
		!projectId && filters.project && filters.project !== 'none' ? filters.project : ''
	);
	let newPriority = $state<TodoPriority>('normal');
	let adding = $state(false);
	let addError = $state('');
	let addInput: HTMLInputElement | undefined = $state();
	let searchInput: HTMLInputElement | undefined = $state();

	const effectiveProject = $derived(projectId || filters.project);
	const hasFilters = $derived(hasActiveTodoFilters(filters, { scopedToProject }));

	const statusOptions = $derived<{ id: TodoStatusView; label: string }[]>([
		{ id: 'active', label: t('todos.filter.active') },
		{ id: 'in_progress', label: t('todos.filter.in_progress') },
		{ id: 'blocked', label: t('todos.filter.blocked') },
		{ id: 'done', label: t('todos.filter.done') },
		{ id: 'canceled', label: t('todos.filter.canceled') },
		{ id: 'all', label: t('todos.filter.all') }
	]);

	const groups = $derived.by(() => {
		const list = items ?? [];
		if (filters.status !== 'active' || filters.sort !== 'default') {
			return list.length ? [{ key: 'flat' as const, label: '', items: list }] : [];
		}
		const order: TodoStatus[] = ['in_progress', 'blocked', 'open'];
		return order
			.map((st) => ({
				key: st,
				label: t(`todos.status.${st}` as MessageKey),
				items: list.filter((td) => td.status === st)
			}))
			.filter((g) => g.items.length > 0);
	});

	let reqSeq = 0;
	let loadedFilterKey = '';

	const filterKey = $derived(
		`${laneId}|${effectiveProject}|${filters.status}|${filters.priority}|${filters.sort}|${filters.q}|${filters.page}`
	);

	function syncSearchDraftFromUrl(scope: string, urlQ: string) {
		const scopeChanged = scope !== lastScope;
		lastScope = scope;
		const isSelfNavigationEcho = !scopeChanged && urlQ === lastSubmittedQ;
		lastSubmittedQ = undefined;
		if (isSelfNavigationEcho) return;
		if (scopeChanged || untrack(() => searchDraft.trim()) !== urlQ) {
			clearTimeout(searchTimer);
			searchTimer = undefined;
			searchDraft = urlQ;
		}
	}

	$effect(() => {
		syncSearchDraftFromUrl(`${laneId}|${projectId}`, filters.q);
	});

	$effect(() => () => clearTimeout(searchTimer));

	function setFilters(patch: Partial<TodoBoardFilters>) {
		clearTimeout(searchTimer);
		searchTimer = undefined;
		const pendingQ = searchDraft.trim();
		const mergedPatch: Partial<TodoBoardFilters> =
			patch.q !== undefined || pendingQ === filters.q ? patch : { ...patch, q: pendingQ };
		const nextUrl = applyTodoFilters(page.url, mergedPatch, { scopedToProject });
		if (nextUrl.href !== page.url.href) {
			const nextQ = (mergedPatch.q ?? filters.q).trim();
			if (nextQ !== filters.q) lastSubmittedQ = nextQ;
			void goto(nextUrl, { replace: true, reset: false });
		}
	}

	function onSearchInput() {
		clearTimeout(searchTimer);
		searchTimer = undefined;
		const nextQ = searchDraft.trim();
		if (nextQ === '') {
			setFilters({ q: '' });
			return;
		}
		searchTimer = setTimeout(() => {
			searchTimer = undefined;
			setFilters({ q: searchDraft.trim() });
		}, 180);
	}

	async function load(mode: 'reset' | 'refresh' = 'reset') {
		const seq = ++reqSeq;
		const currentPage = filters.page;
		if (mode === 'reset' && items !== null) busy = true;
		try {
			const res = await api.todos(laneId, {
				project: effectiveProject || undefined,
				status: filters.status,
				priority: filters.priority || undefined,
				q: filters.q || undefined,
				sort: filters.sort === 'default' ? undefined : filters.sort,
				limit: PAGE_SIZE,
				offset: (currentPage - 1) * PAGE_SIZE
			});
			if (seq !== reqSeq) return;
			if (res.items.length === 0 && currentPage > 1) {
				const target = lastTodoPage(res.total, PAGE_SIZE);
				if (target !== currentPage) {
					setFilters({ page: target });
					return;
				}
			}
			items = res.items;
			total = res.total;
			error = null;
		} catch (err) {
			if (seq === reqSeq) error = err;
		} finally {
			if (seq === reqSeq) busy = false;
		}
	}

	$effect(() => {
		const key = filterKey;
		void lane.todosVersion;
		const filterChanged = key !== loadedFilterKey;
		loadedFilterKey = key;
		untrack(() => {
			void load(filterChanged ? 'reset' : 'refresh');
		});
	});

	$effect(() => {
		void laneId;
		void effectiveProject;
		return poll(() => (newTitle.trim() ? undefined : load('refresh')), 30_000);
	});

	function statusIcon(status: TodoStatus): IconName {
		switch (status) {
			case 'in_progress':
				return 'circleDot';
			case 'blocked':
				return 'alert';
			case 'done':
				return 'checkCircle';
			case 'canceled':
				return 'ban';
			default:
				return 'circle';
		}
	}

	function nextQuickStatus(status: TodoStatus): TodoStatus {
		if (status === 'done' || status === 'canceled') return 'open';
		return 'done';
	}

	async function quickAdd(e: SubmitEvent) {
		e.preventDefault();
		const title = newTitle.trim();
		if (!title) {
			addError = t('todos.titleRequired');
			addInput?.focus();
			return;
		}
		adding = true;
		addError = '';
		try {
			const targetProject = projectId || newProject || undefined;
			const created = await api.createTodo(laneId, {
				project_id: targetProject,
				title,
				priority: newPriority
			});
			newTitle = '';
			newPriority = 'normal';
			toasts.show(t('todos.created', { n: created.number }));
			lane.todosChanged();
		} catch (err) {
			addError = errorMessage(err);
		} finally {
			adding = false;
		}
	}

	async function quickToggle(td: Todo) {
		const next = nextQuickStatus(td.status);
		busyIds = { ...busyIds, [td.id]: true };
		try {
			await api.updateTodo(laneId, td.number, { status: next });
			toasts.show(t('todo.statusUpdated', { status: t(`todos.status.${next}` as MessageKey) }));
			lane.todosChanged();
		} catch (err) {
			toasts.show(errorMessage(err), 'error');
		} finally {
			const copy = { ...busyIds };
			delete copy[td.id];
			busyIds = copy;
		}
	}

	async function copyTodoPrompt(td: Todo) {
		const ok = await copyText(agentPrompt(td, 'advance'));
		if (ok) toasts.show(t('todos.promptCopied'));
	}

	function clearFilters() {
		clearTimeout(searchTimer);
		searchTimer = undefined;
		lastSubmittedQ = undefined;
		searchDraft = '';
		const nextUrl = clearTodoFiltersUrl(page.url);
		if (nextUrl.href !== page.url.href) {
			void goto(nextUrl, { replace: true, reset: false });
		}
	}

	function onWindowKey(e: KeyboardEvent) {
		if (e.metaKey || e.ctrlKey || e.altKey) return;
		const el = document.activeElement;
		if (
			el instanceof HTMLInputElement ||
			el instanceof HTMLTextAreaElement ||
			el instanceof HTMLSelectElement ||
			(el instanceof HTMLElement && el.isContentEditable)
		) {
			return;
		}
		if (e.key === '/') {
			e.preventDefault();
			searchInput?.focus();
		} else if (e.key === 'c') {
			e.preventDefault();
			addInput?.focus();
		}
	}
</script>

<svelte:window onkeydown={onWindowKey} />

<div class="board">
	<p class="section-desc intro">
		<Rich text={projectId ? t('todos.projectDesc') : t('todos.desc')} />
	</p>

	<form class="quick-add card" onsubmit={quickAdd} novalidate>
		<Icon name="plus" size={14} class="qa-icon" />
		<input
			bind:this={addInput}
			class="qa-input"
			bind:value={newTitle}
			placeholder={t('todos.quickAddPlaceholder')}
			aria-label={t('todos.quickAddPlaceholder')}
			disabled={adding}
			autocomplete="off"
		/>
		{#if !projectId && (lane.projects?.length ?? 0) > 0}
			<select
				class="select qa-select"
				bind:value={newProject}
				aria-label={t('todo.project')}
				disabled={adding}
			>
				<option value="">{t('todo.inbox')}</option>
				{#each lane.projects ?? [] as p (p.id)}
					<option value={p.id}>{p.name}</option>
				{/each}
			</select>
		{/if}
		<select
			class="select qa-prio"
			bind:value={newPriority}
			aria-label={t('todo.priority')}
			disabled={adding}
		>
			<option value="high">{t('todos.priority.high')}</option>
			<option value="normal">{t('todos.priority.normal')}</option>
			<option value="low">{t('todos.priority.low')}</option>
		</select>
		<button type="submit" class="btn btn-primary btn-sm" disabled={adding}>
			{t('todos.quickAddButton')}
		</button>
	</form>
	{#if addError}<p class="error-text qa-err" role="alert">{addError}</p>{/if}

	<div class="filters">
		<Segmented
			options={statusOptions}
			value={filters.status}
			onchange={(v) => setFilters({ status: v })}
			label={t('todos.filter.statusLabel')}
		/>
		<div class="filter-controls">
			{#if !projectId}
				<select
					class="select filter-sel"
					value={filters.project}
					onchange={(e) => setFilters({ project: e.currentTarget.value })}
					aria-label={t('todo.project')}
				>
					<option value="">{t('todos.filter.allProjects')}</option>
					<option value="none">{t('todos.filter.inbox')}</option>
					{#each lane.projects ?? [] as p (p.id)}
						<option value={p.id}>{p.name}</option>
					{/each}
					{#if filters.project && filters.project !== 'none' && !(lane.projects ?? []).some((p) => p.id === filters.project)}
						<option value={filters.project}>
							{items?.find((td) => td.project_id === filters.project)?.project_name ||
								filters.project}
						</option>
					{/if}
				</select>
			{/if}
			<select
				class="select filter-sel"
				value={filters.priority}
				onchange={(e) => setFilters({ priority: parseTodoPriority(e.currentTarget.value) })}
				aria-label={t('todo.priority')}
			>
				<option value="">{t('todos.filter.allPriorities')}</option>
				<option value="high">{t('todos.priority.high')}</option>
				<option value="normal">{t('todos.priority.normal')}</option>
				<option value="low">{t('todos.priority.low')}</option>
			</select>
			<select
				class="select filter-sel"
				value={filters.sort}
				onchange={(e) => setFilters({ sort: parseTodoSort(e.currentTarget.value) })}
				aria-label="Sort"
			>
				<option value="default">{t('todos.sort.default')}</option>
				<option value="updated">{t('todos.sort.updated')}</option>
				<option value="newest">{t('todos.sort.newest')}</option>
			</select>
			<div class="search-wrap">
				<Icon name="search" size={13} class="search-ic" />
				<input
					bind:this={searchInput}
					type="search"
					class="input search"
					bind:value={searchDraft}
					oninput={onSearchInput}
					placeholder={t('todos.filter.searchPlaceholder')}
					aria-label={t('todos.filter.searchPlaceholder')}
				/>
			</div>
		</div>
	</div>

	{#if error && !items}
		<ErrorState {error} onretry={() => load('reset')} />
	{:else if items === null}
		<div class="card skel-list" aria-busy="true">
			{#each [0, 1, 2, 3] as i (i)}
				<div class="skel-row">
					<span class="skeleton" style:width="36px" style:height="12px"></span>
					<span class="skeleton" style:width="{55 + i * 8}%" style:height="12px"></span>
				</div>
			{/each}
		</div>
	{:else if items.length === 0}
		{#if hasFilters}
			<EmptyState icon="search" title={t('todos.noMatch')}>
				<button type="button" class="btn btn-sm" onclick={clearFilters}>
					{t('todos.clearFilters')}
				</button>
			</EmptyState>
		{:else}
			<EmptyState
				icon="checkSquare"
				title={t('todos.emptyTitle')}
				body={projectName ? t('todos.emptyBody') : t('todos.emptyBody')}
			/>
		{/if}
	{:else}
		<div class="results">
			<div class={['groups', busy && 'busy']}>
				{#each groups as group (group.key)}
					<section class="group">
						{#if group.label}
							<h3 class={['group-head', `st-${group.key}`]}>
								<Icon name={statusIcon(group.key as TodoStatus)} size={13} />
								<span>{group.label}</span>
								<span class="gcount tnum">{group.items.length}</span>
							</h3>
						{/if}
						<ul class="card list">
							{#each group.items as td (td.id)}
								{@const href = resolve('/(app)/lanes/[lane]/todos/[todo]', {
									lane: laneId,
									todo: String(td.number)
								})}
								<li class={['row', `st-${td.status}`]}>
									<button
										type="button"
										class={['st-btn', `st-${td.status}`]}
										aria-label={t(`todos.status.${td.status}` as MessageKey)}
										title={td.status === 'done' || td.status === 'canceled'
											? t('todos.status.open')
											: t('todos.status.done')}
										disabled={busyIds[td.id]}
										onclick={() => quickToggle(td)}
									>
										<Icon name={statusIcon(td.status)} size={15} />
									</button>
									<span class="num mono tnum">#{td.number}</span>
									<div class="main">
										<div class="title-line">
											<a {href} class="title stretch">{td.title}</a>
											{#if td.priority === 'high'}
												<Badge tone="amber">{t('todos.priority.high')}</Badge>
											{:else if td.priority === 'low'}
												<Badge tone="neutral">{t('todos.priority.low')}</Badge>
											{/if}
											{#if td.checklist_total > 0}
												<span
													class={[
														'check-pill mono tnum',
														td.checklist_done === td.checklist_total && 'done'
													]}
												>
													{td.checklist_done}/{td.checklist_total}
												</span>
											{/if}
											{#each td.tags as tag (tag)}
												<span class="tag-pill">#{tag}</span>
											{/each}
										</div>
										<div class="sub">
											{#if !projectId && td.project_name}
												<span class="proj-chip">
													<Icon name="folder" size={11} />
													{td.project_name}
												</span>
											{:else if !projectId}
												<span class="proj-chip inbox">{t('todos.filter.inbox')}</span>
											{/if}
											{#if showRowStatusBadge(filters.status, filters.sort)}
												<Badge
													tone={td.status === 'done'
														? 'green'
														: td.status === 'blocked'
															? 'red'
															: td.status === 'in_progress'
																? 'accent'
																: 'neutral'}
												>
													{t(`todos.status.${td.status}` as MessageKey)}
												</Badge>
											{/if}
											{#if td.status === 'in_progress' && td.claimed_by_name}
												<span class="claimed"
													>{t('todos.claimedBy', { who: td.claimed_by_name })}</span
												>
											{/if}
											{#if td.note_count > 0}
												<span class="notes-ind tnum">
													<Icon name="message" size={11} />
													{td.note_count}
												</span>
											{/if}
										</div>
									</div>
									<div class="tail">
										<span class="updated">
											<RelTime
												time={td.updated_at}
												prefix={(r: string) =>
													t('todos.updatedBy', { time: r, who: td.updated_by_name })}
											/>
										</span>
										<button
											type="button"
											class="btn btn-sm btn-ghost btn-icon prompt-btn"
											aria-label={t('todos.copyPrompt')}
											title={t('todos.copyPrompt')}
											onclick={() => copyTodoPrompt(td)}
										>
											<Icon name="sparkle" size={14} />
										</button>
									</div>
								</li>
							{/each}
						</ul>
					</section>
				{/each}
			</div>

			{#if total > PAGE_SIZE}
				<Pager
					{total}
					limit={PAGE_SIZE}
					bind:offset={
						() => (filters.page - 1) * PAGE_SIZE,
						(next) => setFilters({ page: Math.floor(next / PAGE_SIZE) + 1 })
					}
					{busy}
				/>
			{:else}
				<div class="foot">
					<span class="count faint tnum">{tn('todos.summary', total)}</span>
				</div>
			{/if}
		</div>
	{/if}
</div>

<style>
	.board {
		display: grid;
		gap: 14px;
		min-width: 0;
	}
	.intro {
		max-width: 72ch;
	}
	.quick-add {
		display: flex;
		align-items: center;
		gap: 8px;
		padding: 6px 8px 6px 12px;
	}
	.quick-add :global(.qa-icon) {
		color: var(--fg-3);
	}
	.qa-input {
		flex: 1;
		min-width: 0;
		height: 30px;
		border: 0;
		background: transparent;
		color: var(--fg);
		font-size: var(--text-sm);
	}
	.qa-input::placeholder {
		color: var(--fg-3);
	}
	.qa-input:focus {
		outline: none;
	}
	.quick-add:focus-within {
		box-shadow:
			0 0 0 1px var(--border-strong),
			0 0 0 3px var(--focus-ring, transparent);
	}
	.qa-select {
		width: auto;
		max-width: 170px;
		height: 26px;
		font-size: var(--text-xs);
	}
	.qa-prio {
		width: auto;
		height: 26px;
		font-size: var(--text-xs);
	}
	.qa-err {
		margin: -6px 0 0 4px;
	}
	.filters {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
	}
	.filter-controls {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px;
	}
	.filter-sel {
		width: auto;
		height: 28px;
		font-size: var(--text-xs);
	}
	.search-wrap {
		position: relative;
		display: flex;
		align-items: center;
	}
	.search-wrap :global(.search-ic) {
		position: absolute;
		left: 9px;
		color: var(--fg-3);
		pointer-events: none;
	}
	.search {
		height: 28px;
		width: 168px;
		padding-left: 28px;
		font-size: var(--text-xs);
	}
	.skel-list {
		overflow: hidden;
	}
	.skel-row {
		display: flex;
		align-items: center;
		gap: 14px;
		padding: 14px 16px;
	}
	.skel-row + .skel-row {
		border-top: 1px solid var(--border);
	}
	.results {
		min-width: 0;
	}
	.groups {
		display: grid;
		gap: 20px;
	}
	.groups.busy {
		opacity: 0.65;
		transition: opacity var(--dur-1) var(--ease);
	}
	.group {
		display: grid;
		gap: 8px;
		min-width: 0;
	}
	.group-head {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		margin: 0;
		font-size: var(--text-xs);
		font-weight: 600;
		letter-spacing: 0.02em;
		color: var(--fg-2);
	}
	.group-head.st-in_progress :global(svg) {
		color: var(--accent);
	}
	.group-head.st-blocked :global(svg) {
		color: var(--red);
	}
	.group-head.st-open :global(svg) {
		color: var(--fg-3);
	}
	.gcount {
		font-weight: 500;
		color: var(--fg-3);
	}
	.list {
		overflow: hidden;
	}
	.row {
		position: relative;
		display: grid;
		grid-template-columns: 24px auto minmax(0, 1fr) auto;
		align-items: center;
		gap: 10px 12px;
		padding: 11px 12px 11px 14px;
		transition: background-color var(--dur-1) var(--ease);
	}
	.row + .row {
		border-top: 1px solid var(--border);
	}
	.row:hover {
		background: var(--surface-2);
	}
	.row.st-done .title,
	.row.st-canceled .title {
		color: var(--fg-3);
		text-decoration: line-through;
		text-decoration-color: var(--fg-4);
	}
	.st-btn {
		position: relative;
		z-index: 2;
		width: 24px;
		height: 24px;
		border-radius: 6px;
		display: inline-grid;
		place-items: center;
		color: var(--fg-3);
		transition:
			background-color var(--dur-1) var(--ease),
			color var(--dur-1) var(--ease);
	}
	.st-btn:hover {
		background: var(--hover);
		color: var(--fg);
	}
	.st-btn.st-in_progress {
		color: var(--accent);
	}
	.st-btn.st-blocked {
		color: var(--red);
	}
	.st-btn.st-done {
		color: var(--green);
	}
	.st-btn.st-canceled {
		color: var(--fg-4);
	}
	.num {
		font-size: var(--text-xs);
		color: var(--fg-3);
		min-width: 28px;
	}
	.main {
		display: grid;
		gap: 4px;
		min-width: 0;
	}
	.title-line {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px 8px;
		min-width: 0;
	}
	.title {
		font-weight: 500;
		font-size: var(--text-sm);
		color: var(--fg);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		max-width: 100%;
	}
	.stretch::after {
		content: '';
		position: absolute;
		inset: 0;
	}
	.stretch:focus-visible {
		outline: none;
	}
	.stretch:focus-visible::after {
		outline: 2px solid var(--focus);
		outline-offset: -2px;
	}
	.check-pill {
		font-size: 11px;
		color: var(--fg-3);
		padding: 1px 6px;
		border-radius: 4px;
		background: var(--hover);
	}
	.check-pill.done {
		background: var(--green-soft);
		color: var(--green);
	}
	.tag-pill {
		font-size: 11px;
		color: var(--fg-3);
		padding: 0 5px;
		border-radius: 4px;
		box-shadow: inset 0 0 0 1px var(--border);
	}
	.sub {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px 10px;
		font-size: var(--text-xs);
		color: var(--fg-3);
	}
	.sub:empty {
		display: none;
	}
	.proj-chip {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		color: var(--fg-2);
	}
	.proj-chip.inbox {
		color: var(--fg-3);
	}
	.claimed {
		color: var(--accent-text);
	}
	.notes-ind {
		display: inline-flex;
		align-items: center;
		gap: 3px;
	}
	.tail {
		display: flex;
		align-items: center;
		gap: 8px;
	}
	.updated {
		font-size: var(--text-xs);
		color: var(--fg-3);
		white-space: nowrap;
	}
	.prompt-btn {
		position: relative;
		z-index: 2;
		color: var(--fg-3);
		opacity: 0;
		transition:
			opacity var(--dur-1) var(--ease),
			color var(--dur-1) var(--ease);
	}
	.row:hover .prompt-btn,
	.row:focus-within .prompt-btn {
		opacity: 1;
	}
	.prompt-btn:hover {
		color: var(--accent-text);
	}
	.foot {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		margin-top: 10px;
	}
	.count {
		font-size: var(--text-xs);
	}
	@media (max-width: 860px) {
		.quick-add {
			flex-wrap: wrap;
		}
		.qa-input {
			flex-basis: calc(100% - 26px);
		}
		.row {
			grid-template-columns: 24px auto minmax(0, 1fr);
		}
		.tail {
			grid-column: 3;
			justify-content: space-between;
		}
		.prompt-btn {
			opacity: 1;
		}
		.search-wrap {
			flex: 1 1 100%;
		}
		.search {
			width: 100%;
		}
	}
</style>
