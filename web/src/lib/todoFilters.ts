export const TODO_STATUS_VIEWS = [
	'active',
	'in_progress',
	'blocked',
	'done',
	'canceled',
	'all'
] as const;
export type TodoStatusView = (typeof TODO_STATUS_VIEWS)[number];

export const TODO_SORT_MODES = ['default', 'updated', 'newest'] as const;
export type TodoSortMode = (typeof TODO_SORT_MODES)[number];

export const TODO_PRIORITY_FILTERS = ['', 'high', 'normal', 'low'] as const;
export type TodoPriorityFilter = (typeof TODO_PRIORITY_FILTERS)[number];

export interface TodoBoardFilters {
	status: TodoStatusView;
	project: string;
	priority: TodoPriorityFilter;
	sort: TodoSortMode;
	q: string;
	page: number;
}

export interface TodoFilterOptions {
	scopedToProject?: boolean;
}

export type TodoSearchParams = Pick<URLSearchParams, 'get'>;
export type TodoFilterUrl = Pick<URL, 'href'> & { readonly searchParams: TodoSearchParams };

const TODO_FILTER_KEYS = ['status', 'project', 'priority', 'sort', 'q', 'page'] as const;
const POSITIVE_INT_RE = /^[1-9]\d*$/;
export const MAX_TODO_PAGE = 100_000_000;

function parseAllowed<const T extends readonly string[]>(
	allowed: T,
	raw: string | null | undefined,
	fallback: T[number]
): T[number] {
	if (raw == null) return fallback;
	for (const option of allowed) {
		if (option === raw) return option;
	}
	return fallback;
}

export function parseTodoStatus(raw: string | null | undefined): TodoStatusView {
	return parseAllowed(TODO_STATUS_VIEWS, raw, 'active');
}

export function parseTodoPriority(raw: string | null | undefined): TodoPriorityFilter {
	return parseAllowed(TODO_PRIORITY_FILTERS, raw, '');
}

export function parseTodoSort(raw: string | null | undefined): TodoSortMode {
	return parseAllowed(TODO_SORT_MODES, raw, 'default');
}

export function parseTodoPage(raw: string | number | null | undefined): number {
	if (typeof raw === 'number') {
		return Number.isSafeInteger(raw) && raw >= 1 && raw <= MAX_TODO_PAGE ? raw : 1;
	}
	if (typeof raw === 'string') {
		const trimmed = raw.trim();
		if (!POSITIVE_INT_RE.test(trimmed)) return 1;
		const n = Number(trimmed);
		return Number.isSafeInteger(n) && n >= 1 && n <= MAX_TODO_PAGE ? n : 1;
	}
	return 1;
}

export function lastTodoPage(total: number, pageSize: number): number {
	return Math.max(1, Math.ceil(Math.max(0, total) / Math.max(1, pageSize)));
}

export function parseTodoFilters(
	params: TodoSearchParams,
	opts?: TodoFilterOptions
): TodoBoardFilters {
	return {
		status: parseTodoStatus(params.get('status')),
		project: opts?.scopedToProject ? '' : (params.get('project') ?? '').trim(),
		priority: parseTodoPriority(params.get('priority')),
		sort: parseTodoSort(params.get('sort')),
		q: (params.get('q') ?? '').trim(),
		page: parseTodoPage(params.get('page'))
	};
}

export function applyTodoFilters(
	url: TodoFilterUrl,
	patch: Partial<TodoBoardFilters>,
	opts?: TodoFilterOptions
): URL {
	const current = parseTodoFilters(url.searchParams, opts);
	const status = patch.status !== undefined ? parseTodoStatus(patch.status) : current.status;
	const project = opts?.scopedToProject
		? ''
		: (patch.project !== undefined ? patch.project : current.project).trim();
	const priority =
		patch.priority !== undefined ? parseTodoPriority(patch.priority) : current.priority;
	const sort = patch.sort !== undefined ? parseTodoSort(patch.sort) : current.sort;
	const q = (patch.q !== undefined ? patch.q : current.q).trim();
	const filtersChanged =
		status !== current.status ||
		project !== current.project ||
		priority !== current.priority ||
		sort !== current.sort ||
		q !== current.q;
	const page =
		patch.page !== undefined ? parseTodoPage(patch.page) : filtersChanged ? 1 : current.page;

	const merged: TodoBoardFilters = { status, project, priority, sort, q, page };

	const next = new URL(url.href);
	if (merged.status !== 'active') next.searchParams.set('status', merged.status);
	else next.searchParams.delete('status');

	if (!opts?.scopedToProject && merged.project !== '') {
		next.searchParams.set('project', merged.project);
	} else {
		next.searchParams.delete('project');
	}

	if (merged.priority !== '') next.searchParams.set('priority', merged.priority);
	else next.searchParams.delete('priority');

	if (merged.sort !== 'default') next.searchParams.set('sort', merged.sort);
	else next.searchParams.delete('sort');

	if (merged.q !== '') next.searchParams.set('q', merged.q);
	else next.searchParams.delete('q');

	if (merged.page > 1) next.searchParams.set('page', String(merged.page));
	else next.searchParams.delete('page');

	return next;
}

export function clearTodoFiltersUrl(url: Pick<URL, 'href'>): URL {
	const next = new URL(url.href);
	for (const key of TODO_FILTER_KEYS) {
		next.searchParams.delete(key);
	}
	return next;
}

export function hasActiveTodoFilters(filters: TodoBoardFilters, opts?: TodoFilterOptions): boolean {
	return (
		(!opts?.scopedToProject && filters.project !== '') ||
		filters.priority !== '' ||
		filters.q !== '' ||
		filters.status !== 'active'
	);
}

export function showRowStatusBadge(status: TodoStatusView, sort: TodoSortMode): boolean {
	return status === 'all' || (status === 'active' && sort !== 'default');
}
