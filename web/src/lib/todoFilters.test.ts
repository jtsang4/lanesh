import assert from 'node:assert/strict';
import test from 'node:test';
import {
	MAX_TODO_PAGE,
	TODO_PRIORITY_FILTERS,
	TODO_SORT_MODES,
	TODO_STATUS_VIEWS,
	applyTodoFilters,
	clearTodoFiltersUrl,
	hasActiveTodoFilters,
	lastTodoPage,
	parseTodoFilters,
	parseTodoPage,
	showRowStatusBadge,
	type TodoBoardFilters
} from './todoFilters.ts';

test('parseTodoPage accepts bounded positive integers and falls back to 1', () => {
	assert.equal(parseTodoPage(1), 1);
	assert.equal(parseTodoPage(2), 2);
	assert.equal(parseTodoPage(42), 42);
	assert.equal(parseTodoPage(MAX_TODO_PAGE), MAX_TODO_PAGE);

	assert.equal(parseTodoPage('1'), 1);
	assert.equal(parseTodoPage('3'), 3);
	assert.equal(parseTodoPage('  17  '), 17);
	assert.equal(parseTodoPage(String(MAX_TODO_PAGE)), MAX_TODO_PAGE);

	for (const invalid of [
		0,
		-1,
		-99,
		1.5,
		Number.NaN,
		Number.POSITIVE_INFINITY,
		Number.NEGATIVE_INFINITY,
		MAX_TODO_PAGE + 1,
		Number.MAX_SAFE_INTEGER,
		'',
		'   ',
		'0',
		'01',
		'-2',
		'2.5',
		'2.0',
		'2abc',
		'abc2',
		'+2',
		'1e3',
		String(MAX_TODO_PAGE + 1),
		'999999999999999999999',
		null,
		undefined
	]) {
		assert.equal(parseTodoPage(invalid), 1, `expected fallback 1 for ${String(invalid)}`);
	}
});

test('lastTodoPage computes 1-indexed last page bounds', () => {
	assert.equal(lastTodoPage(0, 20), 1);
	assert.equal(lastTodoPage(1, 20), 1);
	assert.equal(lastTodoPage(20, 20), 1);
	assert.equal(lastTodoPage(21, 20), 2);
	assert.equal(lastTodoPage(40, 20), 2);
	assert.equal(lastTodoPage(41, 20), 3);
	assert.equal(lastTodoPage(-5, 20), 1);
	assert.equal(lastTodoPage(10, 0), 10);
});

test('parseTodoFilters defaults and validates query params at boundary', () => {
	assert.deepEqual(parseTodoFilters(new URLSearchParams()), {
		status: 'active',
		project: '',
		priority: '',
		sort: 'default',
		q: '',
		page: 1
	});

	assert.deepEqual(
		parseTodoFilters(
			new URLSearchParams(
				'status=canceled&project=%20prj_1%20&priority=high&sort=updated&q=%20apple%20pay%20&page=%203%20'
			)
		),
		{
			status: 'canceled',
			project: 'prj_1',
			priority: 'high',
			sort: 'updated',
			q: 'apple pay',
			page: 3
		}
	);

	assert.deepEqual(
		parseTodoFilters(
			new URLSearchParams('status=open&priority=urgent&sort=alpha&project=%20%20&q=%20%20&page=0')
		),
		{
			status: 'active',
			project: '',
			priority: '',
			sort: 'default',
			q: '',
			page: 1
		}
	);

	assert.deepEqual(
		parseTodoFilters(new URLSearchParams('status=CANCELED&priority=HIGH&sort=NEWEST&page=2abc')),
		{
			status: 'active',
			project: '',
			priority: '',
			sort: 'default',
			q: '',
			page: 1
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
	const params = new URLSearchParams('status=canceled&project=prj_1&priority=low&page=2');
	assert.deepEqual(parseTodoFilters(params, { scopedToProject: true }), {
		status: 'canceled',
		project: '',
		priority: 'low',
		sort: 'default',
		q: '',
		page: 2
	});

	const scopedUrl = new URL(
		'https://lanesh.local/lanes/l1/projects/prj_1?tab=todos&project=prj_other&status=done&page=3'
	);
	const next = applyTodoFilters(
		scopedUrl,
		{ status: 'canceled', project: 'prj_2' },
		{ scopedToProject: true }
	);
	assert.equal(next.searchParams.get('tab'), 'todos');
	assert.equal(next.searchParams.get('status'), 'canceled');
	assert.equal(next.searchParams.has('project'), false);
	assert.equal(next.searchParams.has('page'), false);
	assert.equal(scopedUrl.searchParams.get('project'), 'prj_other');
	assert.equal(scopedUrl.searchParams.get('status'), 'done');
	assert.equal(scopedUrl.searchParams.get('page'), '3');

	const scopedNoopProject = applyTodoFilters(
		scopedUrl,
		{ project: 'prj_2' },
		{ scopedToProject: true }
	);
	assert.equal(scopedNoopProject.searchParams.get('page'), '3');
});

test('applyTodoFilters omits defaults, writes non-defaults, trims q, and preserves unrelated params', () => {
	const base = new URL(
		'https://lanesh.local/lanes/l1/projects/prj_1?tab=todos&status=bogus&page=bogus'
	);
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

test('applyTodoFilters manages page serialization and resets page on filter changes', () => {
	const base = new URL('https://lanesh.local/lanes/l1/projects/prj_1?tab=todos&status=done');

	const page2 = applyTodoFilters(base, { page: 2 });
	assert.equal(page2.search, '?tab=todos&status=done&page=2');

	const page1 = applyTodoFilters(page2, { page: 1 });
	assert.equal(page1.search, '?tab=todos&status=done');

	const invalidPage = applyTodoFilters(page2, { page: 0 });
	assert.equal(invalidPage.search, '?tab=todos&status=done');

	const onPage3 = new URL(
		'https://lanesh.local/lanes/l1/projects/prj_1?tab=todos&status=done&project=prj_1&priority=high&sort=updated&q=sms&page=3'
	);

	assert.equal(
		applyTodoFilters(onPage3, { status: 'blocked' }).search,
		'?tab=todos&status=blocked&project=prj_1&priority=high&sort=updated&q=sms'
	);
	assert.equal(
		applyTodoFilters(onPage3, { project: 'prj_2' }).search,
		'?tab=todos&status=done&project=prj_2&priority=high&sort=updated&q=sms'
	);
	assert.equal(
		applyTodoFilters(onPage3, { priority: 'low' }).search,
		'?tab=todos&status=done&project=prj_1&priority=low&sort=updated&q=sms'
	);
	assert.equal(
		applyTodoFilters(onPage3, { sort: 'newest' }).search,
		'?tab=todos&status=done&project=prj_1&priority=high&sort=newest&q=sms'
	);
	assert.equal(
		applyTodoFilters(onPage3, { q: 'webhook' }).search,
		'?tab=todos&status=done&project=prj_1&priority=high&sort=updated&q=webhook'
	);

	assert.equal(applyTodoFilters(onPage3, { status: 'done' }).search, onPage3.search);
	assert.equal(applyTodoFilters(onPage3, { project: '  prj_1  ' }).search, onPage3.search);
	assert.equal(applyTodoFilters(onPage3, { priority: 'high' }).search, onPage3.search);
	assert.equal(applyTodoFilters(onPage3, { sort: 'updated' }).search, onPage3.search);
	assert.equal(applyTodoFilters(onPage3, { q: '  sms  ' }).search, onPage3.search);

	const explicitPageWithFilter = applyTodoFilters(onPage3, { status: 'all', page: 4 });
	assert.equal(
		explicitPageWithFilter.search,
		'?tab=todos&status=all&project=prj_1&priority=high&sort=updated&q=sms&page=4'
	);
});

test('clearTodoFiltersUrl clears all filter params including page and preserves unrelated params', () => {
	const url = new URL(
		'https://lanesh.local/lanes/l1/projects/prj_1?tab=todos&status=canceled&project=prj_1&priority=high&sort=updated&q=sms&page=4&view=compact#top'
	);
	const cleared = clearTodoFiltersUrl(url);
	assert.equal(cleared.search, '?tab=todos&view=compact');
	assert.equal(cleared.hash, '#top');
	assert.equal(url.searchParams.get('status'), 'canceled');
	assert.equal(url.searchParams.get('page'), '4');
});

test('hasActiveTodoFilters treats narrowing filters as active and sort/page alone as inactive', () => {
	const defaults: TodoBoardFilters = {
		status: 'active',
		project: '',
		priority: '',
		sort: 'default',
		q: '',
		page: 1
	};

	assert.equal(hasActiveTodoFilters(defaults), false);
	assert.equal(hasActiveTodoFilters({ ...defaults, sort: 'updated' }), false);
	assert.equal(hasActiveTodoFilters({ ...defaults, sort: 'newest' }), false);
	assert.equal(hasActiveTodoFilters({ ...defaults, page: 3 }), false);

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
