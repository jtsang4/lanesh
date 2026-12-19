<script lang="ts">
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { ApiError, api } from '#lib/api.ts';
	import { copyText } from '#lib/clipboard.ts';
	import Badge from '#lib/components/Badge.svelte';
	import Callout from '#lib/components/Callout.svelte';
	import ConfirmDialog from '#lib/components/ConfirmDialog.svelte';
	import Dialog from '#lib/components/Dialog.svelte';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import ErrorState from '#lib/components/ErrorState.svelte';
	import Icon from '#lib/components/Icon.svelte';
	import Markdown from '#lib/components/Markdown.svelte';
	import Menu, { type MenuItem } from '#lib/components/Menu.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import RelTime from '#lib/components/RelTime.svelte';
	import RenameDialog from '#lib/components/RenameDialog.svelte';
	import Rich from '#lib/components/Rich.svelte';
	import { bytes, errorMessage } from '#lib/format.ts';
	import { t, type MessageKey } from '#lib/i18n/index.svelte.ts';
	import { lane } from '#lib/state/lane.svelte.ts';
	import { poll } from '#lib/state/poll.ts';
	import { toasts } from '#lib/state/toasts.svelte.ts';
	import {
		TODO_PRIORITIES,
		TODO_STATUSES,
		agentPrompt,
		toggleMarkdownTaskAt,
		type TodoPromptMode
	} from '#lib/todos.ts';
	import type { TodoDetail, TodoPriority, TodoRevision, TodoStatus } from '#lib/types.ts';
	import type { PageProps } from './$types';

	let { params }: PageProps = $props();

	/** Keep in step with store.MaxTodoBody. */
	const MAX_BODY = 40 << 10;

	let todo = $state.raw<TodoDetail | null>(null);
	let error = $state.raw<unknown>(null);
	let revisions = $state.raw<TodoRevision[]>([]);

	let editing = $state(false);
	let draft = $state('');
	let editBase = 0;
	let saving = $state(false);
	let saveError = $state('');
	let stale = $state.raw<TodoDetail | null>(null);

	let metaBusy = $state(false);
	let tagInput = $state('');

	let noteDraft = $state('');
	let noteSaving = $state(false);
	let noteError = $state('');

	let renaming = $state(false);
	let deleting = $state(false);
	let viewing = $state.raw<TodoRevision | null>(null);
	let viewOpen = $state(false);

	const notFound = $derived(error instanceof ApiError && error.status === 404);
	const draftSize = $derived(new TextEncoder().encode(draft).length);
	const todoLinkBase = $derived(
		resolve('/(app)/lanes/[lane]/todos', { lane: params.lane }).replace(/\/$/, '') + '/'
	);

	const menuItems = $derived.by<MenuItem[]>(() => {
		if (!todo) return [];
		return [
			{
				label: t('todos.copyAdvance'),
				icon: 'sparkle',
				onselect: () => void copyPrompt('advance')
			},
			{
				label: t('todos.copyRefine'),
				icon: 'code',
				onselect: () => void copyPrompt('refine')
			},
			{
				label: t('todo.rename.title'),
				icon: 'pencil',
				onselect: () => (renaming = true)
			},
			{
				label: t('common.delete'),
				icon: 'trash',
				danger: true,
				onselect: () => (deleting = true)
			}
		];
	});

	let loadSeq = 0;
	let revSeq = 0;

	async function load() {
		const seq = ++loadSeq;
		const laneId = params.lane;
		const ref = params.todo;
		try {
			const td = await api.todo(laneId, ref);
			if (seq !== loadSeq || laneId !== params.lane || ref !== params.todo) return;
			todo = td;
			error = null;
		} catch (err) {
			if (seq === loadSeq && laneId === params.lane && ref === params.todo) error = err;
		}
	}

	async function loadRevisions() {
		const seq = ++revSeq;
		const laneId = params.lane;
		const ref = params.todo;
		try {
			const list = await api.todoRevisions(laneId, ref);
			if (seq === revSeq && laneId === params.lane && ref === params.todo) revisions = list;
		} catch {
			// Secondary panel.
		}
	}

	$effect(() => {
		void params.lane;
		void params.todo;
		loadSeq++;
		revSeq++;
		todo = null;
		error = null;
		revisions = [];
		editing = false;
		saving = false;
		saveError = '';
		stale = null;
		noteDraft = '';
		noteError = '';
		void load();
		void loadRevisions();
		return poll(() => (editing || noteDraft.trim() ? undefined : load()), 30_000);
	});

	function saved(td: TodoDetail) {
		loadSeq++;
		todo = td;
		error = null;
		void loadRevisions();
		lane.todosChanged();
	}

	async function copyPrompt(mode: TodoPromptMode) {
		if (!todo) return;
		const ok = await copyText(agentPrompt(todo, mode));
		if (ok) toasts.show(t('todos.promptCopied'));
	}

	function startEdit() {
		if (!todo) return;
		draft = todo.body;
		editBase = todo.revision;
		saveError = '';
		stale = null;
		editing = true;
	}

	async function saveBody(base = editBase) {
		if (!todo) return;
		if (draftSize > MAX_BODY) {
			saveError = t('todo.bodyTooLong', { limit: bytes(MAX_BODY) });
			return;
		}
		saving = true;
		saveError = '';
		const laneId = params.lane;
		const ref = params.todo;
		const num = todo.number;
		try {
			const td = await api.updateTodo(laneId, num, {
				body: draft,
				base_revision: base
			});
			if (laneId !== params.lane || ref !== params.todo) return;
			stale = null;
			editing = false;
			if (td.revision !== base) toasts.show(t('project.saved', { n: td.revision }));
			saved(td);
		} catch (err) {
			if (laneId !== params.lane || ref !== params.todo) return;
			if (err instanceof ApiError && err.status === 409) {
				const conflict = err.data?.todo as TodoDetail | undefined;
				stale = conflict ?? (await api.todo(laneId, num).catch(() => null));
				if (laneId !== params.lane || ref !== params.todo) return;
				void loadRevisions();
			} else {
				saveError = errorMessage(err);
			}
		} finally {
			if (laneId === params.lane && ref === params.todo) saving = false;
		}
	}

	function useLatest() {
		if (stale) todo = stale;
		stale = null;
		editing = false;
		void loadRevisions();
	}

	function onEditorKey(e: KeyboardEvent) {
		if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
			e.preventDefault();
			void saveBody();
		}
	}

	async function toggleTask(offset: number) {
		if (!todo || metaBusy) return;
		const nextBody = toggleMarkdownTaskAt(todo.body, offset);
		if (nextBody === todo.body) return;
		metaBusy = true;
		try {
			saved(
				await api.updateTodo(params.lane, todo.number, {
					body: nextBody,
					base_revision: todo.revision
				})
			);
		} catch (err) {
			if (err instanceof ApiError && err.status === 409) void load();
			toasts.show(errorMessage(err), 'error');
		} finally {
			metaBusy = false;
		}
	}

	async function patchMeta(patch: {
		status?: TodoStatus;
		priority?: TodoPriority;
		project_id?: string;
		tags?: string[];
	}) {
		if (!todo) return;
		metaBusy = true;
		try {
			const td = await api.updateTodo(params.lane, todo.number, patch);
			saved(td);
		} catch (err) {
			toasts.show(errorMessage(err), 'error');
		} finally {
			metaBusy = false;
		}
	}

	async function addTag(e: SubmitEvent) {
		e.preventDefault();
		if (!todo) return;
		const raw = tagInput.trim().replace(/^#/, '').toLowerCase();
		if (!raw) return;
		if (todo.tags.includes(raw)) {
			tagInput = '';
			return;
		}
		await patchMeta({ tags: [...todo.tags, raw] });
		tagInput = '';
	}

	function removeTag(tag: string) {
		if (!todo) return;
		void patchMeta({ tags: todo.tags.filter((x) => x !== tag) });
	}

	async function submitNote(status?: TodoStatus) {
		if (!todo) return;
		const body = noteDraft.trim();
		if (!body) return;
		noteSaving = true;
		noteError = '';
		try {
			const td = await api.addTodoNote(params.lane, todo.number, { body, status });
			noteDraft = '';
			toasts.show(t('todo.noteAdded'));
			saved(td);
		} catch (err) {
			noteError = errorMessage(err);
		} finally {
			noteSaving = false;
		}
	}

	function onNoteKey(e: KeyboardEvent) {
		if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
			e.preventDefault();
			void submitNote();
		}
	}

	async function deleteNote(noteId: string) {
		if (!todo) return;
		try {
			await api.deleteTodoNote(params.lane, todo.number, noteId);
			toasts.show(t('todo.noteDeleted'));
			await load();
			lane.todosChanged();
		} catch (err) {
			toasts.show(errorMessage(err), 'error');
		}
	}

	async function restore(rev: TodoRevision) {
		if (!todo) return;
		try {
			const td = await api.updateTodo(params.lane, todo.number, {
				title: rev.title,
				body: rev.body,
				base_revision: todo.revision
			});
			viewOpen = false;
			toasts.show(t('todo.restored', { n: rev.revision, m: td.revision }));
			saved(td);
		} catch (err) {
			toasts.show(errorMessage(err), 'error');
		}
	}
</script>

<svelte:head>
	<title
		>{todo ? `#${todo.number} ${todo.title}` : t('todo.back')} · {lane.lane?.name ?? 'Lane'} · Lanesh</title
	>
</svelte:head>

{#if notFound}
	<EmptyState icon="checkSquare" title={t('todo.notFoundTitle')} body={t('todo.notFoundBody')}>
		<a class="btn" href={resolve('/(app)/lanes/[lane]/todos', { lane: params.lane })}>
			<Icon name="arrowLeft" size={14} />
			{t('todo.back')}
		</a>
	</EmptyState>
{:else if error && !todo}
	<ErrorState {error} onretry={load} />
{:else}
	<PageHeader title={todo ? `#${todo.number} ${todo.title}` : undefined} loading={!todo}>
		{#snippet eyebrow()}
			<a href={resolve('/(app)')}>{t('nav.lanes')}</a>
			<Icon name="chevronRight" size={12} />
			<a href={resolve('/(app)/lanes/[lane]', { lane: params.lane })}>{lane.lane?.name ?? '…'}</a>
			<Icon name="chevronRight" size={12} />
			<a href={resolve('/(app)/lanes/[lane]/todos', { lane: params.lane })}>{t('todo.back')}</a>
			{#if todo}
				<Icon name="chevronRight" size={12} />
				<span class="mono">#{todo.number}</span>
			{/if}
		{/snippet}
		{#snippet meta()}
			{#if todo}
				<span class="tnum">{t('project.revision', { n: todo.revision })}</span>
				<RelTime
					time={todo.created_at}
					prefix={(r: string) =>
						t('todos.createdBy', { time: r, who: todo?.created_by_name ?? '' })}
				/>
				<RelTime
					time={todo.updated_at}
					prefix={(r: string) =>
						t('todos.updatedBy', { time: r, who: todo?.updated_by_name ?? '' })}
				/>
			{/if}
		{/snippet}
		{#snippet actions()}
			<button type="button" class="btn" disabled={!todo} onclick={() => copyPrompt('advance')}>
				<Icon name="sparkle" size={13} />
				{t('todos.copyPrompt')}
			</button>
			{#if todo}
				<Menu items={menuItems} />
			{/if}
		{/snippet}
	</PageHeader>

	{#if todo}
		<section class="card meta-bar" aria-label="Todo metadata">
			<div class="meta-field">
				<label class="meta-label" for="td-status">{t('todo.status')}</label>
				<select
					id="td-status"
					class={['select meta-sel', `st-${todo.status}`]}
					value={todo.status}
					disabled={metaBusy}
					onchange={(e) => patchMeta({ status: e.currentTarget.value as TodoStatus })}
				>
					{#each TODO_STATUSES as st (st)}
						<option value={st}>{t(`todos.status.${st}` as MessageKey)}</option>
					{/each}
				</select>
			</div>

			<div class="meta-field">
				<label class="meta-label" for="td-prio">{t('todo.priority')}</label>
				<select
					id="td-prio"
					class="select meta-sel"
					value={todo.priority}
					disabled={metaBusy}
					onchange={(e) => patchMeta({ priority: e.currentTarget.value as TodoPriority })}
				>
					{#each TODO_PRIORITIES as p (p)}
						<option value={p}>{t(`todos.priority.${p}` as MessageKey)}</option>
					{/each}
				</select>
			</div>

			<div class="meta-field">
				<label class="meta-label" for="td-proj">{t('todo.project')}</label>
				<div class="proj-wrap">
					<select
						id="td-proj"
						class="select meta-sel"
						value={todo.project_id ?? ''}
						disabled={metaBusy}
						onchange={(e) => patchMeta({ project_id: e.currentTarget.value })}
					>
						<option value="">{t('todo.inbox')}</option>
						{#each lane.projects ?? [] as p (p.id)}
							<option value={p.id}>{p.name}</option>
						{/each}
					</select>
					{#if todo.project_id}
						<a
							class="btn btn-sm btn-ghost btn-icon"
							href={resolve('/(app)/lanes/[lane]/projects/[project]', {
								lane: params.lane,
								project: todo.project_id
							})}
							title={todo.project_name}
							aria-label={todo.project_name}
						>
							<Icon name="external" size={13} />
						</a>
					{/if}
				</div>
			</div>

			{#if todo.status === 'in_progress' && todo.claimed_by_name}
				<div class="meta-claimed">
					<Badge tone="accent">{t('todos.claimedBy', { who: todo.claimed_by_name })}</Badge>
				</div>
			{/if}

			<div class="meta-field tags-field">
				<span class="meta-label">{t('todo.tags')}</span>
				<div class="tags-row">
					{#each todo.tags as tag (tag)}
						<span class="tag-chip">
							#{tag}
							<button
								type="button"
								class="tag-x"
								aria-label={t('todo.removeTag', { tag })}
								disabled={metaBusy}
								onclick={() => removeTag(tag)}
							>
								<Icon name="x" size={11} />
							</button>
						</span>
					{/each}
					<form class="tag-form" onsubmit={addTag}>
						<input
							class="tag-input"
							bind:value={tagInput}
							placeholder={t('todo.addTagPlaceholder')}
							aria-label={t('todo.addTagPlaceholder')}
							disabled={metaBusy}
							autocomplete="off"
						/>
					</form>
				</div>
			</div>
		</section>
	{/if}

	<div class="split">
		<div class="main-col">
			<section class="block" aria-labelledby="body-title">
				<div class="sh">
					<div>
						<h2 id="body-title" class="section-title">
							{t('todo.body')}
							{#if todo && todo.checklist_total > 0}
								<Badge tone={todo.checklist_done === todo.checklist_total ? 'green' : 'neutral'}>
									{t('todo.checklistProgress', {
										done: todo.checklist_done,
										total: todo.checklist_total
									})}
								</Badge>
							{/if}
						</h2>
						<p class="section-desc"><Rich text={t('todo.bodyDesc')} /></p>
					</div>
					{#if todo && !editing}
						<button type="button" class="btn" onclick={startEdit}>
							<Icon name="pencil" size={13} />
							{t('project.edit')}
						</button>
					{/if}
				</div>

				{#if editing}
					{#if stale}
						<Callout tone="warn">
							<p>
								{t('project.stale', { who: stale.updated_by_name, n: stale.revision })}
							</p>
							<div class="stale-actions">
								<button type="button" class="btn btn-sm" onclick={useLatest}>
									{t('project.useLatest')}
								</button>
								<button
									type="button"
									class="btn btn-sm"
									disabled={saving}
									onclick={() => {
										editBase = stale?.revision ?? editBase;
										void saveBody();
									}}
								>
									{t('project.saveAnyway')}
								</button>
							</div>
						</Callout>
					{/if}
					<div class="editor card">
						<!-- svelte-ignore a11y_autofocus -->
						<textarea
							class="mono"
							bind:value={draft}
							onkeydown={onEditorKey}
							spellcheck="false"
							aria-label={t('todo.body')}
							autofocus></textarea>
						<div class="editor-bar">
							<span class={['size tnum', draftSize > MAX_BODY && 'over']}>
								Markdown · {t('project.contextSize', {
									size: bytes(draftSize),
									limit: bytes(MAX_BODY)
								})}
							</span>
							{#if saveError}<span class="error-text">{saveError}</span>{/if}
							<div class="editor-actions">
								<button type="button" class="btn" onclick={() => (editing = false)}>
									{t('common.cancel')}
								</button>
								<button
									type="button"
									class="btn btn-primary"
									disabled={saving}
									title="⌘/Ctrl + Enter"
									onclick={() => saveBody()}
								>
									{saving ? t('common.saving') : t('common.save')}
								</button>
							</div>
						</div>
					</div>
				{:else if !todo}
					<div class="card doc">
						{#each [75, 92, 62] as w (w)}
							<span class="skeleton" style:width="{w}%" style:height="10px"></span>
						{/each}
					</div>
				{:else if todo.body.trim()}
					<div class="card doc">
						<Markdown source={todo.body} taskLists {todoLinkBase} ontoggleTask={toggleTask} />
					</div>
				{:else}
					<div class="card doc empty">
						<p class="faint">{t('todo.bodyEmpty')}</p>
						<button type="button" class="btn btn-sm" onclick={startEdit}>
							{t('project.edit')}
						</button>
					</div>
				{/if}
			</section>

			<section class="block" aria-labelledby="notes-title">
				<h2 id="notes-title" class="section-title">
					<Icon name="message" size={15} />
					{t('todo.notes')}
					{#if todo}<span class="count tnum">{todo.notes.length}</span>{/if}
				</h2>
				<p class="section-desc">{t('todo.notesDesc')}</p>

				{#if todo}
					{#if todo.notes.length > 0}
						<ol class="notes-list">
							{#each todo.notes as n (n.id)}
								<li class="card note-card">
									<div class="note-head">
										<span class="note-who">{n.actor_name}</span>
										<RelTime time={n.created_at} />
										<button
											type="button"
											class="btn btn-sm btn-ghost btn-icon note-del"
											aria-label={t('todo.noteDelete')}
											title={t('todo.noteDelete')}
											onclick={() => deleteNote(n.id)}
										>
											<Icon name="trash" size={12} />
										</button>
									</div>
									<div class="note-body">
										<Markdown source={n.body} {todoLinkBase} />
									</div>
								</li>
							{/each}
						</ol>
					{:else}
						<p class="faint notes-empty">{t('todo.notesEmpty')}</p>
					{/if}

					<div class="card note-composer">
						<textarea
							bind:value={noteDraft}
							onkeydown={onNoteKey}
							placeholder={t('todo.notePlaceholder')}
							aria-label={t('todo.notePlaceholder')}
							rows={3}></textarea>
						<div class="composer-bar">
							{#if noteError}<span class="error-text">{noteError}</span>{/if}
							<div class="composer-actions">
								{#if todo.status !== 'blocked' && todo.status !== 'done'}
									<button
										type="button"
										class="btn btn-sm"
										disabled={noteSaving || !noteDraft.trim()}
										onclick={() => submitNote('blocked')}
									>
										{t('todo.noteAddBlock')}
									</button>
								{/if}
								{#if todo.status !== 'done'}
									<button
										type="button"
										class="btn btn-sm"
										disabled={noteSaving || !noteDraft.trim()}
										onclick={() => submitNote('done')}
									>
										{t('todo.noteAddDone')}
									</button>
								{/if}
								<button
									type="button"
									class="btn btn-primary btn-sm"
									disabled={noteSaving || !noteDraft.trim()}
									title="⌘/Ctrl + Enter"
									onclick={() => submitNote()}
								>
									{t('todo.noteAdd')}
								</button>
							</div>
						</div>
					</div>
				{/if}
			</section>
		</div>

		<section class="block history" aria-labelledby="hist-title">
			<h2 id="hist-title" class="section-title">
				<Icon name="history" size={15} />
				{t('todo.history')}
			</h2>
			<p class="section-desc">{t('todo.historyDesc')}</p>
			<ol class="card revs">
				{#each revisions as r, i (r.revision)}
					<li>
						<button
							type="button"
							class="rev"
							onclick={() => {
								viewing = r;
								viewOpen = true;
							}}
						>
							<span class="rn tnum">#{r.revision}</span>
							<span class="rmeta">
								<span class="rwho">{r.updated_by_name}</span>
								<RelTime time={r.updated_at} />
							</span>
							<span class="rtitle">
								{#if i === 0}<Badge tone="green">{t('project.current')}</Badge>{/if}
								<span class="truncate">{r.title}</span>
							</span>
						</button>
					</li>
				{/each}
			</ol>
		</section>
	</div>
{/if}

{#if todo}
	{@const td = todo}
	<RenameDialog
		bind:open={renaming}
		title={t('todo.rename.title')}
		label={t('common.name')}
		initial={td.title}
		required={t('todos.titleRequired')}
		onsave={async (title: string) => {
			saved(await api.updateTodo(params.lane, td.number, { title }));
		}}
	/>
	<ConfirmDialog
		bind:open={deleting}
		title={t('todo.delete.title', { n: td.number })}
		body={t('todo.delete.body')}
		confirmLabel={t('todo.delete.confirm')}
		onconfirm={async () => {
			await api.deleteTodo(params.lane, td.number);
			toasts.show(t('todo.deleted', { n: td.number }));
			lane.todosChanged();
			await goto(resolve('/(app)/lanes/[lane]/todos', { lane: params.lane }));
		}}
	/>
{/if}

{#if viewing && todo}
	{@const r = viewing}
	<Dialog
		bind:open={viewOpen}
		title={t('todo.revisionTitle', { n: todo.number, rev: r.revision })}
		width={720}
	>
		<div class="rev-view">
			<h3 class="rev-h">{r.title}</h3>
			{#if r.body.trim()}
				<div class="rev-doc"><Markdown source={r.body} taskLists /></div>
			{:else}
				<p class="faint">{t('todo.bodyEmpty')}</p>
			{/if}
		</div>
		{#snippet footer()}
			<button type="button" class="btn" onclick={() => (viewOpen = false)}>
				{t('common.close')}
			</button>
			<button
				type="button"
				class="btn btn-primary"
				disabled={!todo || (r.title === todo.title && r.body === todo.body)}
				onclick={() => restore(r)}
			>
				{t('todo.restore')}
			</button>
		{/snippet}
	</Dialog>
{/if}

<style>
	.meta-bar {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-end;
		gap: 12px 18px;
		padding: 12px 16px;
		margin-bottom: 28px;
	}
	.meta-field {
		display: grid;
		gap: 4px;
	}
	.meta-label {
		font-size: var(--text-2xs);
		font-weight: 500;
		color: var(--fg-3);
	}
	.meta-sel {
		width: auto;
		height: 28px;
		font-size: var(--text-xs);
		min-width: 108px;
	}
	.meta-claimed {
		display: flex;
		align-items: center;
		height: 28px;
	}
	.meta-sel.st-in_progress {
		color: var(--accent-text);
	}
	.meta-sel.st-blocked {
		color: var(--red);
	}
	.meta-sel.st-done {
		color: var(--green);
	}
	.proj-wrap {
		display: flex;
		align-items: center;
		gap: 4px;
	}
	.tags-field {
		flex: 1;
		min-width: 180px;
	}
	.tags-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px;
		min-height: 28px;
	}
	.tag-chip {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 22px;
		padding: 0 4px 0 7px;
		border-radius: 5px;
		background: var(--hover);
		font-size: var(--text-2xs);
		color: var(--fg-2);
	}
	.tag-x {
		width: 16px;
		height: 16px;
		border-radius: 3px;
		display: inline-grid;
		place-items: center;
		color: var(--fg-3);
	}
	.tag-x:hover {
		background: var(--active);
		color: var(--fg);
	}
	.tag-form {
		display: inline-flex;
	}
	.tag-input {
		height: 24px;
		width: 100px;
		padding: 0 6px;
		border: 1px dashed var(--border-strong);
		border-radius: 5px;
		background: transparent;
		color: var(--fg);
		font-size: var(--text-xs);
	}
	.tag-input::placeholder {
		color: var(--fg-3);
	}
	.tag-input:focus {
		outline: none;
		border-style: solid;
		border-color: var(--focus);
	}
	.split {
		display: grid;
		grid-template-columns: minmax(0, 1fr) 300px;
		gap: 28px;
		align-items: start;
	}
	.main-col {
		min-width: 0;
	}
	.block {
		margin-bottom: 32px;
		min-width: 0;
	}
	.section-title {
		display: flex;
		align-items: center;
		gap: 8px;
	}
	.section-title :global(svg) {
		color: var(--fg-3);
	}
	.section-desc {
		margin-bottom: 14px;
		max-width: 72ch;
	}
	.count {
		font-size: var(--text-xs);
		font-weight: 400;
		color: var(--fg-3);
	}
	.sh {
		display: flex;
		align-items: flex-end;
		justify-content: space-between;
		gap: 16px;
		margin-bottom: 14px;
	}
	.sh .section-desc {
		margin-bottom: 0;
	}
	.doc {
		display: grid;
		gap: 10px;
		padding: 20px 24px;
	}
	.doc.empty {
		justify-items: start;
	}
	.editor {
		display: grid;
		overflow: hidden;
	}
	.editor textarea {
		min-height: 320px;
		field-sizing: content;
		max-height: 70vh;
		padding: 16px 18px;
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
	.editor:focus-within,
	.note-composer:focus-within {
		box-shadow:
			0 0 0 1px var(--border-strong),
			0 0 0 3px var(--focus-ring, transparent);
	}
	.editor-bar {
		display: flex;
		align-items: center;
		gap: 12px;
		padding: 10px 12px 10px 18px;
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
	.notes-list {
		display: grid;
		gap: 10px;
		margin-bottom: 12px;
	}
	.notes-empty {
		font-size: var(--text-sm);
		margin-bottom: 12px;
	}
	.note-card {
		padding: 12px 16px;
		display: grid;
		gap: 8px;
	}
	.note-head {
		display: flex;
		align-items: center;
		gap: 10px;
		font-size: var(--text-xs);
		color: var(--fg-3);
	}
	.note-who {
		font-weight: 500;
		color: var(--fg);
	}
	.note-del {
		margin-left: auto;
		opacity: 0;
		color: var(--fg-3);
		transition: opacity var(--dur-1) var(--ease);
	}
	.note-card:hover .note-del,
	.note-card:focus-within .note-del {
		opacity: 1;
	}
	.note-body :global(.prose) {
		font-size: var(--text-sm);
	}
	.note-composer {
		display: grid;
		overflow: hidden;
	}
	.note-composer textarea {
		width: 100%;
		padding: 12px 14px;
		border: 0;
		resize: vertical;
		background: transparent;
		color: var(--fg);
		font-size: var(--text-sm);
		line-height: 1.6;
	}
	.note-composer textarea:focus {
		outline: none;
	}
	.composer-bar {
		display: flex;
		align-items: center;
		gap: 10px;
		padding: 8px 10px 8px 14px;
		border-top: 1px solid var(--border);
		background: var(--surface-2);
	}
	.composer-actions {
		margin-left: auto;
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
	}
	.revs {
		overflow: hidden;
	}
	.revs li + li {
		border-top: 1px solid var(--border);
	}
	.rev {
		display: grid;
		grid-template-columns: 34px minmax(0, 1fr);
		grid-template-areas: 'n meta' 'n title';
		gap: 2px 8px;
		width: 100%;
		padding: 9px 14px;
		text-align: left;
		transition: background-color var(--dur-1) var(--ease);
	}
	.rev:hover {
		background: var(--surface-2);
	}
	.rn {
		grid-area: n;
		font-size: var(--text-xs);
		color: var(--fg-3);
		padding-top: 1px;
	}
	.rmeta {
		grid-area: meta;
		display: flex;
		justify-content: space-between;
		gap: 8px;
		font-size: var(--text-xs);
		color: var(--fg-3);
		min-width: 0;
	}
	.rwho {
		color: var(--fg);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.rtitle {
		grid-area: title;
		display: flex;
		align-items: center;
		gap: 6px;
		font-size: var(--text-xs);
		color: var(--fg-2);
		min-width: 0;
	}
	.truncate {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.rev-view {
		display: grid;
		gap: 14px;
	}
	.rev-h {
		margin: 0;
		font-size: var(--text-md);
		font-weight: 600;
	}
	.rev-doc {
		padding-top: 12px;
		border-top: 1px solid var(--border);
	}
	@media (max-width: 960px) {
		.split {
			grid-template-columns: minmax(0, 1fr);
		}
		.note-del {
			opacity: 1;
		}
	}
</style>
