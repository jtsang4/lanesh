import assert from 'node:assert/strict';
import test from 'node:test';
import { scanMarkdownTasks, toggleMarkdownTask, toggleMarkdownTaskAt } from './tasks.ts';

test('scanMarkdownTasks mirrors store.ChecklistProgress fixtures', () => {
	const cases = [
		{
			name: 'mixed unordered and fenced blocks',
			body: [
				'# Plan',
				'- [x] First task',
				'- [ ] Second task',
				'  * [X] Nested done',
				'  + [ ] Nested open',
				'```markdown',
				'- [ ] Ignored inside code block',
				'- [x] Also ignored',
				'```',
				'~~~',
				'- [ ] Ignored in tilde fence',
				'~~~',
				'- plain bullet',
				'- [x]not a checkbox (no space)',
				'- [ ] Final task'
			].join('\n'),
			wantDone: 2,
			wantTotal: 5
		},
		{
			name: 'ordered nested and repeated tasks',
			body: [
				'1. [ ] Same',
				'2) [x] Second ordered',
				'  - [ ] Same',
				'  * [X] Nested checked',
				'1234567890. [ ] Too many digits'
			].join('\n'),
			wantDone: 2,
			wantTotal: 4
		},
		{
			name: 'inline backticks and short tildes do not open fence',
			body: [
				'`code`',
				'- [ ] After single backtick',
				'```inline```',
				'- [x] After inline triple backtick',
				'~~strikethrough~~',
				'- [ ] after strike',
				'~approx',
				'- [ ] after tilde',
				'```',
				'- [ ] Inside real fence',
				'```',
				'- [ ] After real fence'
			].join('\n'),
			wantDone: 1,
			wantTotal: 5
		},
		{
			name: 'CRLF endings',
			body: '- [ ] One\r\n1. [x] Two\r\n```md\r\n- [ ] Hidden\r\n```\r\n+ [X] Three\r\n',
			wantDone: 2,
			wantTotal: 3
		},
		{
			name: 'malformed markers',
			body: [
				'- [] empty',
				'- [ ]no-space',
				'1.[ ] no space after marker',
				'-[ ] no space after dash',
				'- [y] bad mark',
				'- [ ] '
			].join('\n'),
			wantDone: 0,
			wantTotal: 1
		}
	];

	for (const tc of cases) {
		const tasks = scanMarkdownTasks(tc.body);
		const done = tasks.filter((t) => t.checked).length;
		assert.equal(done, tc.wantDone, `${tc.name}: done`);
		assert.equal(tasks.length, tc.wantTotal, `${tc.name}: total`);
	}
});

test('toggleMarkdownTaskAt toggles only the targeted character and preserves CRLF', () => {
	const src = [
		'`inline`',
		'```inline```',
		'1. [ ] Same',
		'2) [x] Second ordered',
		'  - [ ] Same',
		'```md',
		'- [ ] Inside fence',
		'```',
		'+ [X] Last'
	].join('\r\n');

	const tasks = scanMarkdownTasks(src);
	assert.deepEqual(
		tasks.map((t) => ({ checked: t.checked, line: t.line })),
		[
			{ checked: false, line: '1. [ ] Same' },
			{ checked: true, line: '2) [x] Second ordered' },
			{ checked: false, line: '- [ ] Same' },
			{ checked: true, line: '+ [X] Last' }
		]
	);

	// Toggle the second "Same" item (nested).
	const toggledNested = toggleMarkdownTaskAt(src, tasks[2].checkOffset);
	assert.equal(
		toggledNested,
		[
			'`inline`',
			'```inline```',
			'1. [ ] Same',
			'2) [x] Second ordered',
			'  - [x] Same',
			'```md',
			'- [ ] Inside fence',
			'```',
			'+ [X] Last'
		].join('\r\n')
	);

	// Toggle uppercase [X] back to [ ].
	const toggledLast = toggleMarkdownTaskAt(src, tasks[3].checkOffset);
	assert.equal(
		toggledLast,
		[
			'`inline`',
			'```inline```',
			'1. [ ] Same',
			'2) [x] Second ordered',
			'  - [ ] Same',
			'```md',
			'- [ ] Inside fence',
			'```',
			'+ [ ] Last'
		].join('\r\n')
	);

	// Invalid offsets leave input unchanged.
	assert.equal(toggleMarkdownTaskAt(src, 0), src);
	assert.equal(toggleMarkdownTaskAt(src, -1), src);
	assert.equal(toggleMarkdownTaskAt(src, src.length), src);
	assert.equal(toggleMarkdownTaskAt(src, 4), src);

	// Index wrapper matches offset toggle.
	assert.equal(toggleMarkdownTask(src, 2), toggledNested);
});
