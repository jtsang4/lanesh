export interface MarkdownTask {
	/** UTF-16 code unit offset of the `' ' | 'x' | 'X'` character inside `src`. */
	checkOffset: number;
	checked: boolean;
	/** Trimmed raw source line (without trailing `\r`). */
	line: string;
}

function isDigit(ch: string): boolean {
	return ch >= '0' && ch <= '9';
}

function parseFence(
	line: string,
	start: number
): { char: string; len: number; rest: string } | null {
	const ch = line[start];
	if (ch !== '`' && ch !== '~') return null;
	let n = 0;
	while (start + n < line.length && line[start + n] === ch) n++;
	if (n < 3) return null;
	return { char: ch, len: n, rest: line.slice(start + n) };
}

/**
 * Scans GFM task list items outside fenced code blocks, preserving exact UTF-16
 * offsets into `src`. Must stay aligned with `store.ChecklistProgress`.
 */
export function scanMarkdownTasks(src: string): MarkdownTask[] {
	const tasks: MarkdownTask[] = [];
	let inFence = false;
	let fenceChar = '';
	let fenceLen = 0;

	let lineStart = 0;
	while (lineStart <= src.length) {
		const nl = src.indexOf('\n', lineStart);
		const lineEnd = nl === -1 ? src.length : nl;
		const raw =
			lineEnd > lineStart && src[lineEnd - 1] === '\r'
				? src.slice(lineStart, lineEnd - 1)
				: src.slice(lineStart, lineEnd);

		let i = 0;
		while (i < raw.length && (raw[i] === ' ' || raw[i] === '\t')) i++;

		const fence = i < raw.length ? parseFence(raw, i) : null;
		if (fence) {
			if (!inFence) {
				// Per CommonMark, backtick fence info strings may not contain backticks.
				if (fence.char !== '`' || !fence.rest.includes('`')) {
					inFence = true;
					fenceChar = fence.char;
					fenceLen = fence.len;
					if (nl === -1) break;
					lineStart = nl + 1;
					continue;
				}
			} else if (fence.char === fenceChar && fence.len >= fenceLen && fence.rest.trim() === '') {
				inFence = false;
				if (nl === -1) break;
				lineStart = nl + 1;
				continue;
			}
		}

		if (!inFence && i < raw.length) {
			let p = i;
			let okMarker = false;
			if (raw[p] === '-' || raw[p] === '*' || raw[p] === '+') {
				p++;
				okMarker = true;
			} else {
				let digits = 0;
				while (p < raw.length && isDigit(raw[p]) && digits < 10) {
					p++;
					digits++;
				}
				if (digits >= 1 && digits <= 9 && p < raw.length && (raw[p] === '.' || raw[p] === ')')) {
					p++;
					okMarker = true;
				}
			}

			if (okMarker) {
				const wsStart = p;
				while (p < raw.length && (raw[p] === ' ' || raw[p] === '\t')) p++;
				if (
					p > wsStart &&
					p + 3 < raw.length &&
					raw[p] === '[' &&
					(raw[p + 1] === ' ' || raw[p + 1] === 'x' || raw[p + 1] === 'X') &&
					raw[p + 2] === ']' &&
					(raw[p + 3] === ' ' || raw[p + 3] === '\t')
				) {
					tasks.push({
						checkOffset: lineStart + p + 1,
						checked: raw[p + 1] !== ' ',
						line: raw.trim()
					});
				}
			}
		}

		if (nl === -1) break;
		lineStart = nl + 1;
	}

	return tasks;
}

/**
 * Toggles the task checkbox character at an exact UTF-16 offset into `src`,
 * leaving line endings and all other characters untouched.
 */
export function toggleMarkdownTaskAt(src: string, checkOffset: number): string {
	if (!Number.isInteger(checkOffset) || checkOffset < 1 || checkOffset >= src.length - 1) {
		return src;
	}
	if (src[checkOffset - 1] !== '[' || src[checkOffset + 1] !== ']') return src;
	const ch = src[checkOffset];
	if (ch !== ' ' && ch !== 'x' && ch !== 'X') return src;
	const next = ch === ' ' ? 'x' : ' ';
	return `${src.slice(0, checkOffset)}${next}${src.slice(checkOffset + 1)}`;
}

/** Toggles the `targetIndex`-th GFM task list checkbox outside fenced code blocks. */
export function toggleMarkdownTask(src: string, targetIndex: number): string {
	const task = scanMarkdownTasks(src)[targetIndex];
	return task ? toggleMarkdownTaskAt(src, task.checkOffset) : src;
}
