// Renders untrusted Markdown content (SKILL.md, project context, todo bodies/notes).
// Markdown is converted with marked and always sanitized with DOMPurify before use.
import DOMPurify from 'dompurify';
import { Marked, type Tokens } from 'marked';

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
		let taskIdx = 0;
		const linkBase = opts.todoLinkBase ?? '';
		const instance = new Marked({
			gfm: true,
			breaks: false,
			async: false,
			renderer: {
				checkbox() {
					// Handled inside listitem so task items get clean semantic markup.
					return '';
				},
				listitem(token: Tokens.ListItem) {
					if (!opts.taskLists || !token.task) {
						return false;
					}
					const i = taskIdx++;
					const checked = Boolean(token.checked);
					const inner = this.parser.parse(token.tokens);
					return `<li class="task-item${checked ? ' task-done' : ''}"><span class="task-box" data-task-index="${i}" data-checked="${checked}" role="checkbox" aria-checked="${checked}" tabindex="0"></span><div class="task-content">${inner}</div></li>\n`;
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
		ADD_ATTR: ['data-task-index', 'data-checked', 'role', 'aria-checked', 'tabindex'],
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
