// Renders untrusted Markdown content (SKILL.md, project context, todo bodies/notes).
// Markdown is converted with marked and always sanitized with DOMPurify before use.
import DOMPurify from 'dompurify';
import { Marked, type Tokens } from 'marked';
import { scanMarkdownTasks } from './tasks.ts';

const baseMarked = new Marked({ gfm: true, breaks: false, async: false });

let hooked = false;

function setupPurify() {
	if (hooked) return;
	hooked = true;
	DOMPurify.addHook('afterSanitizeAttributes', (node) => {
		if (node.tagName === 'A') {
			const href = node.getAttribute('href') ?? '';
			// In-document anchors and internal SPA routes stay inside the app.
			if (!href.startsWith('#') && !href.startsWith('/')) {
				node.setAttribute('target', '_blank');
				node.setAttribute('rel', 'noopener noreferrer');
			}
		}
	});
}

export interface Frontmatter {
	fields: [string, string][];
	body: string;
}

/** Splits simple YAML frontmatter (`key: value` lines) from the Markdown body. */
export function splitFrontmatter(src: string): Frontmatter {
	const m = /^---\r?\n([\s\S]*?)\r?\n---\r?\n?/.exec(src);
	if (!m) return { fields: [], body: src };
	const fields: [string, string][] = [];
	let last: [string, string] | undefined;
	for (const line of m[1].split(/\r?\n/)) {
		const kv = /^([A-Za-z0-9_-]+):\s*(.*)$/.exec(line);
		if (kv) {
			last = [kv[1], kv[2].replace(/^(['"])(.*)\1$/, '$2')];
			fields.push(last);
		} else if (last && /^\s+\S/.test(line)) {
			last[1] = `${last[1]} ${line.trim()}`.trim();
		}
	}
	return { fields, body: src.slice(m[0].length) };
}

export interface RenderMarkdownOptions {
	/** Render GFM task list items as accessible, clickable checkbox spans. */
	taskLists?: boolean;
	/** Base path for linking standalone `#12` todo references (e.g. `/lanes/ln_1/todos/`). */
	todoLinkBase?: string;
}

/** Returns sanitized HTML. Images are dropped: they would load remote URLs. */
export function renderMarkdown(src: string, opts: RenderMarkdownOptions = {}): string {
	setupPurify();
	let html: string;
	if (!opts.taskLists && !opts.todoLinkBase) {
		html = baseMarked.parse(src) as string;
	} else {
		const tasks = opts.taskLists ? scanMarkdownTasks(src) : [];
		let taskCursor = 0;
		let blockquoteDepth = 0;
		const linkBase = opts.todoLinkBase ?? '';
		const instance = new Marked({
			gfm: true,
			breaks: false,
			async: false,
			renderer: {
				blockquote(token: Tokens.Blockquote) {
					blockquoteDepth++;
					try {
						return `<blockquote>\n${this.parser.parse(token.tokens)}</blockquote>\n`;
					} finally {
						blockquoteDepth--;
					}
				},
				checkbox() {
					// Handled inside listitem so task items get clean semantic markup.
					return '';
				},
				listitem(token: Tokens.ListItem) {
					if (!opts.taskLists || !token.task) {
						return false;
					}
					const checked = Boolean(token.checked);
					// Match the parent item and advance before recursing into nested list items.
					let matchedOffset: number | null = null;
					if (blockquoteDepth === 0) {
						const nl = token.raw.indexOf('\n');
						const firstLine = (nl === -1 ? token.raw : token.raw.slice(0, nl))
							.replace(/\r$/, '')
							.trim();
						for (let i = taskCursor; i < tasks.length; i++) {
							const candidate = tasks[i];
							if (candidate.checked === checked && candidate.line === firstLine) {
								matchedOffset = candidate.checkOffset;
								taskCursor = i + 1;
								break;
							}
						}
					}
					const inner = this.parser.parse(token.tokens);
					const box =
						matchedOffset !== null
							? `<span class="task-box" data-task-offset="${matchedOffset}" data-checked="${checked}" role="checkbox" aria-checked="${checked}" tabindex="0"></span>`
							: `<span class="task-box task-static" data-checked="${checked}" aria-hidden="true"></span>`;
					return `<li class="task-item${checked ? ' task-done' : ''}">${box}<div class="task-content">${inner}</div></li>\n`;
				},
				text(token: Tokens.Text | Tokens.Escape) {
					if (!linkBase) return false;
					if ('tokens' in token && token.tokens) {
						return this.parser.parseInline(token.tokens);
					}
					const escaped = escapeHtml(token.text);
					// Link standalone #12 references without touching HTML entities (&#123;).
					return escaped.replace(
						/(^|[\s([（【，。；：、])#([1-9]\d{0,6})(?=$|[\s)\]）】.,;:!?，。；：、])/g,
						(_, pre: string, num: string) =>
							`${pre}<a class="todo-ref" href="${linkBase}${num}">#${num}</a>`
					);
				}
			}
		});
		html = instance.parse(src) as string;
	}
	return DOMPurify.sanitize(html, {
		USE_PROFILES: { html: true },
		ADD_ATTR: ['data-task-offset', 'data-checked', 'role', 'aria-checked', 'tabindex'],
		FORBID_TAGS: [
			'img',
			'style',
			'form',
			'input',
			'button',
			'iframe',
			'video',
			'audio',
			'picture',
			'source'
		],
		FORBID_ATTR: ['style', 'srcset']
	});
}

function escapeHtml(s: string): string {
	return s
		.replaceAll('&', '&amp;')
		.replaceAll('<', '&lt;')
		.replaceAll('>', '&gt;')
		.replaceAll('"', '&quot;')
		.replaceAll("'", '&#39;');
}
