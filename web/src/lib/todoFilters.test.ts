import assert from 'node:assert/strict';
import test from 'node:test';
import {
	TODO_PRIORITY_FILTERS,
	TODO_SORT_MODES,
	TODO_STATUS_VIEWS,
	applyTodoFilters,
	clearTodoFiltersUrl,
	hasActiveTodoFilters,
	parseTodoFilters,
	showRowStatusBadge,
	type TodoBoardFilters
} from './todoFilters.ts';

test('parseTodoFilters defaults and validates query params at boundary', () => {
	assert.deepEqual(parseTodoFilters(new URLSearchParams()), {
		status: 'active',
		project: '',
		priority: '',
		sort: 'default',
		q: ''
	});

	assert.deepEqual(
		parseTodoFilters(
			new URLSearchParams(
				'status=canceled&project=%20prj_1%20&priority=high&sort=updated&q=%20apple%20pay%20'
			)
		),
		{
			status: 'canceled',
			project: 'prj_1',
			priority: 'high',
			sort: 'updated',
			q: 'apple pay'
		}
	);

	assert.deepEqual(
		parseTodoFilters(
			new URLSearchParams('status=open&priority=urgent&sort=alpha&project=%20%20&q=%20%20')
		),
		{
			status: 'active',
			project: '',
			priority: '',
			sort: 'default',
			q: ''
		}
	);

	assert.deepEqual(
		parseTodoFilters(new URLSearchParams('status=CANCELED&priority=HIGH&sort=NEWEST')),
		{
			status: 'active',
			project: '',
			priority: '',
			sort: 'default',
			q: ''
		}
	);

	for (const status of TODO_STATUS_VIEWS) {
		assert.equal(parseTodoFilters(new URLSearchParams({ status })).status, status);
	}
	for (const priority of TODO_PRIORITY_FILTERS) {
		assert.equal(parseTodoFilters(new URLSearchParams({ priority })).priority, priority);
	}
	for (const sort of TODO_SORT_MODES) {
		assert.equal(parseTodoFilters(new URLSearchParams({ sort })).sort, sort);
	}
});

test('parseTodoFilters and applyTodoFilters enforce scopedToProject', () => {
	const params = new URLSearchParams('status=canceled&project=prj_1&priority=low');
	assert.deepEqual(parseTodoFilters(params, { scopedToProject: true }), {
		status: 'canceled',
		project: '',
		priority: 'low',
		sort: 'default',
		q: ''
	});

	const scopedUrl = new URL(
		'https://lanesh.local/lanes/l1/projects/prj_1?tab=todos&project=prj_other&status=done'
	);
	const next = applyTodoFilters(
		scopedUrl,
		{ status: 'canceled', project: 'prj_2' },
		{ scopedToProject: true }
	);
	assert.equal(next.searchParams.get('tab'), 'todos');
	assert.equal(next.searchParams.get('status'), 'canceled');
	assert.equal(next.searchParams.has('project'), false);
	assert.equal(scopedUrl.searchParams.get('project'), 'prj_other');
	assert.equal(scopedUrl.searchParams.get('status'), 'done');
});

test('applyTodoFilters omits defaults, writes non-defaults, trims q, and preserves unrelated params', () => {
	const base = new URL('https://lanesh.local/lanes/l1/projects/prj_1?tab=todos&status=bogus');
	const filtered = applyTodoFilters(base, {
		status: 'canceled',
		project: '  prj_1  ',
		priority: 'high',
		sort: 'newest',
		q: '  retry backoff  '
	});
	assert.equal(
		filtered.search,
		'?tab=todos&status=canceled&project=prj_1&priority=high&sort=newest&q=retry+backoff'
	);

	const reset = applyTodoFilters(filtered, {
		status: 'active',
		project: '',
		priority: '',
		sort: 'default',
		q: '   '
	});
	assert.equal(reset.search, '?tab=todos');

	const cleaned = applyTodoFilters(base, { priority: 'normal' });
	assert.equal(cleaned.search, '?tab=todos&priority=normal');
});

test('clearTodoFiltersUrl clears all 5 filter params and preserves unrelated params', () => {
	const url = new URL(
		'https://lanesh.local/lanes/l1/projects/prj_1?tab=todos&status=canceled&project=prj_1&priority=high&sort=updated&q=sms&view=compact#top'
	);
	const cleared = clearTodoFiltersUrl(url);
	assert.equal(cleared.search, '?tab=todos&view=compact');
	assert.equal(cleared.hash, '#top');
	assert.equal(url.searchParams.get('status'), 'canceled');
});

test('hasActiveTodoFilters treats narrowing filters as active and sort alone as inactive', () => {
	const defaults: TodoBoardFilters = {
		status: 'active',
		project: '',
		priority: '',
		sort: 'default',
		q: ''
	};

	assert.equal(hasActiveTodoFilters(defaults), false);
	assert.equal(hasActiveTodoFilters({ ...defaults, sort: 'updated' }), false);
	assert.equal(hasActiveTodoFilters({ ...defaults, sort: 'newest' }), false);

	assert.equal(hasActiveTodoFilters({ ...defaults, status: 'canceled' }), true);
	assert.equal(hasActiveTodoFilters({ ...defaults, status: 'done' }), true);
	assert.equal(hasActiveTodoFilters({ ...defaults, status: 'in_progress' }), true);
	assert.equal(hasActiveTodoFilters({ ...defaults, status: 'blocked' }), true);
	assert.equal(hasActiveTodoFilters({ ...defaults, status: 'all' }), true);

	assert.equal(hasActiveTodoFilters({ ...defaults, priority: 'high' }), true);
	assert.equal(hasActiveTodoFilters({ ...defaults, q: 'webhook' }), true);
	assert.equal(hasActiveTodoFilters({ ...defaults, project: 'prj_1' }), true);
	assert.equal(
		hasActiveTodoFilters({ ...defaults, project: 'prj_1' }, { scopedToProject: true }),
		false
	);
});

test('showRowStatusBadge covers all (status, sort) combinations', () => {
	const expected: Record<
		(typeof TODO_STATUS_VIEWS)[number],
		Record<(typeof TODO_SORT_MODES)[number], boolean>
	> = {
		active: { default: false, updated: true, newest: true },
		in_progress: { default: false, updated: false, newest: false },
		blocked: { default: false, updated: false, newest: false },
		done: { default: false, updated: false, newest: false },
		canceled: { default: false, updated: false, newest: false },
		all: { default: true, updated: true, newest: true }
	};

	for (const status of TODO_STATUS_VIEWS) {
		for (const sort of TODO_SORT_MODES) {
			assert.equal(
				showRowStatusBadge(status, sort),
				expected[status][sort],
				`status=${status}, sort=${sort}`
			);
		}
	}
});
