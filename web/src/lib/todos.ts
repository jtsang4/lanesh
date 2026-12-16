import { i18n } from './i18n/index.svelte';
import type { Todo, TodoPriority, TodoStatus } from './types';

export const TODO_STATUSES: TodoStatus[] = ['open', 'in_progress', 'blocked', 'done', 'canceled'];
export const TODO_PRIORITIES: TodoPriority[] = ['high', 'normal', 'low'];

export type TodoPromptMode = 'advance' | 'refine';

/** Builds a concise, self-contained instruction to paste into an AI agent. */
export function agentPrompt(
	todo: Pick<Todo, 'number' | 'title' | 'project_name'>,
	mode: TodoPromptMode
): string {
	const zh = i18n.locale === 'zh-CN';
	const proj = todo.project_name;
	if (mode === 'refine') {
		if (zh) {
			return proj
				? `请通过 Lanesh 读取项目 "${proj}"（get_project）和待办 #${todo.number}（get_todo，标题：「${todo.title}」），结合代码库调研后，用 update_todo 补充完善 #${todo.number} 的方案、关键路径与 - [ ] 清单，保持状态为 open 暂不实施。`
				: `请通过 Lanesh 读取待办 #${todo.number}（get_todo，标题：「${todo.title}」），调研相关环境与代码后，用 update_todo 完善 #${todo.number} 的方案与 - [ ] 清单，保持状态为 open 暂不实施。`;
		}
		return proj
			? `Use Lanesh to read project "${proj}" (get_project) and todo #${todo.number} (get_todo: "${todo.title}"). Inspect the codebase and enrich #${todo.number}'s body with technical approach, file pointers, and a - [ ] checklist via update_todo, keeping its status open.`
			: `Use Lanesh to read todo #${todo.number} (get_todo: "${todo.title}"). Investigate and enrich #${todo.number}'s body with context, approach, and a - [ ] checklist via update_todo, keeping its status open.`;
	}
	if (zh) {
		return proj
			? `请通过 Lanesh 读取项目 "${proj}"（get_project）和待办 #${todo.number}（get_todo，标题：「${todo.title}」），先将 #${todo.number} 标记为 in_progress 并按项目规范推进；如遇阻塞切为 blocked 并记录 note，完成后更新为 done 并附结果摘要。`
			: `请通过 Lanesh 读取待办 #${todo.number}（get_todo，标题：「${todo.title}」），先标记为 in_progress 并推进实施；如遇阻塞切为 blocked 并记录 note，完成后更新为 done 并附结果摘要。`;
	}
	return proj
		? `Use Lanesh to read project "${proj}" (get_project) and todo #${todo.number} (get_todo: "${todo.title}"). Claim #${todo.number} as in_progress, follow the project's rules, and implement it. If blocked, set status=blocked with a note; when finished, mark done with a summary note.`
		: `Use Lanesh to read todo #${todo.number} (get_todo: "${todo.title}"). Claim #${todo.number} as in_progress and advance it. If blocked, set status=blocked with a note; when finished, mark done with a summary note.`;
}

/** Toggles the `index`-th GFM task list checkbox outside fenced code blocks. */
export function toggleMarkdownTask(src: string, targetIndex: number): string {
	const lines = src.split('\n');
	let inFence = false;
	let fenceChar = '';
	let fenceLen = 0;
	let idx = 0;

	for (let i = 0; i < lines.length; i++) {
		const raw = lines[i];
		const trimmed = raw.replace(/^[ \t]+/, '');
		if (trimmed.length >= 3 && (trimmed[0] === '`' || trimmed[0] === '~')) {
			const ch = trimmed[0];
			let n = 0;
			while (n < trimmed.length && trimmed[n] === ch) n++;
			if (!inFence) {
				inFence = true;
				fenceChar = ch;
				fenceLen = n;
				continue;
			}
			if (ch === fenceChar && n >= fenceLen && trimmed.slice(n).trim() === '') {
				inFence = false;
				continue;
			}
		}
		if (inFence) continue;
		const m = /^([ \t]*[-*+][ \t]+\[)([ xX])(\][ \t].*)$/.exec(raw);
		if (!m) continue;
		if (idx === targetIndex) {
			const next = m[2] === ' ' ? 'x' : ' ';
			lines[i] = `${m[1]}${next}${m[3]}`;
			return lines.join('\n');
		}
		idx++;
	}
	return src;
}
