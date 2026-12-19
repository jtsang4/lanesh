import { goto } from '$app/navigation';
import { resolve } from '$app/paths';
import type {
	AuditEntry,
	CreatedKey,
	Info,
	Key,
	KeyKind,
	Lane,
	LaneSkill,
	Machine,
	Project,
	ProjectLocation,
	ProjectRevision,
	ProjectSummary,
	Session,
	SkillIndex,
	SkillReadResult,
	Todo,
	TodoDetail,
	TodoPriority,
	TodoRevision,
	TodoStatus
} from './types';

export class ApiError extends Error {
	readonly status: number;
	readonly data?: Record<string, unknown>;

	constructor(status: number, message: string, data?: Record<string, unknown>) {
		super(message);
		this.name = 'ApiError';
		this.status = status;
		this.data = data;
	}
}

let redirecting = false;
let sessionExpiredHandler: (() => void) | undefined;

export function setSessionExpiredHandler(fn: () => void) {
	sessionExpiredHandler = fn;
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
	const res = await send(method, path, body);
	if (res.status === 204) return undefined as T;
	return (await res.json()) as T;
}

/** A page of a list, with the counts the server sends in response headers. */
export interface Page<T> {
	items: T[];
	/** Items matching the query across all pages. */
	total: number;
	headers: Headers;
}

async function requestPage<T>(path: string, query: Record<string, unknown>): Promise<Page<T>> {
	const res = await send('GET', path + queryString(query));
	return {
		items: (await res.json()) as T[],
		total: Number(res.headers.get('X-Total-Count') ?? 0),
		headers: res.headers
	};
}

function queryString(query: Record<string, unknown>) {
	const q = new URLSearchParams();
	for (const [k, v] of Object.entries(query)) {
		if (v !== undefined && v !== '' && v !== false && v !== null) q.set(k, String(v));
	}
	const qs = q.toString();
	return qs ? `?${qs}` : '';
}

async function send(method: string, path: string, body?: unknown): Promise<Response> {
	let res: Response;
	try {
		res = await fetch(`/api/v1${path}`, {
			method,
			credentials: 'same-origin',
			headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
			body: body === undefined ? undefined : JSON.stringify(body)
		});
	} catch {
		throw new ApiError(0, 'network');
	}
	if (res.status === 401 && path !== '/login') {
		sessionExpired();
		throw new ApiError(401, 'authentication required');
	}
	if (!res.ok) {
		let message = res.statusText;
		let payload: Record<string, unknown> | undefined;
		try {
			const data = (await res.json()) as Record<string, unknown>;
			payload = data;
			if (typeof data.error === 'string' && data.error) message = data.error;
		} catch {
			// Non-JSON error body; keep the status text.
		}
		throw new ApiError(res.status, message, payload);
	}
	return res;
}

/** Sends the user to the login page, remembering where they were. */
function sessionExpired() {
	sessionExpiredHandler?.();
	if (redirecting || location.pathname === resolve('/login')) return;
	redirecting = true;
	const next = location.pathname + location.search;
	void goto(`${resolve('/login')}?expired=1&next=${encodeURIComponent(next)}`, {
		replace: true
	}).finally(() => {
		redirecting = false;
	});
}

const enc = encodeURIComponent;

export const api = {
	session: () => request<Session>('GET', '/session'),
	login: (token: string) => request<{ authenticated: boolean }>('POST', '/login', { token }),
	logout: () => request<void>('POST', '/logout'),
	info: () => request<Info>('GET', '/info'),

	lanes: () => request<Lane[]>('GET', '/lanes'),
	lane: (id: string) => request<Lane>('GET', `/lanes/${enc(id)}`),
	createLane: (name: string) => request<Lane>('POST', '/lanes', { name }),
	renameLane: (id: string, name: string) => request<Lane>('PATCH', `/lanes/${enc(id)}`, { name }),
	deleteLane: (id: string) => request<void>('DELETE', `/lanes/${enc(id)}`),

	machines: (lane: string) => request<Machine[]>('GET', `/lanes/${enc(lane)}/machines`),
	renameMachine: (lane: string, id: string, name: string) =>
		request<{ name: string }>('PATCH', `/lanes/${enc(lane)}/machines/${enc(id)}`, { name }),
	removeMachine: (lane: string, id: string) =>
		request<void>('DELETE', `/lanes/${enc(lane)}/machines/${enc(id)}`),
	machineSkills: (lane: string, id: string) =>
		request<SkillIndex>('GET', `/lanes/${enc(lane)}/machines/${enc(id)}/skills`),
	readSkill: (lane: string, id: string, skill: string, path?: string) =>
		request<SkillReadResult>(
			'GET',
			`/lanes/${enc(lane)}/machines/${enc(id)}/skills/${enc(skill)}${path ? `?path=${enc(path)}` : ''}`
		),

	laneSkills: (lane: string) => request<LaneSkill[]>('GET', `/lanes/${enc(lane)}/skills`),

	/** Keys, active ones first and then newest first. */
	keys: (
		lane: string,
		query: { kind?: KeyKind; status?: 'active' | 'inactive'; limit: number; offset?: number }
	) => requestPage<Key>(`/lanes/${enc(lane)}/keys`, query),
	createKey: (lane: string, kind: KeyKind, name: string, expiresInDays?: number) =>
		request<CreatedKey>('POST', `/lanes/${enc(lane)}/keys`, {
			kind,
			name,
			expires_in_days: expiresInDays || undefined
		}),
	revokeKey: (lane: string, id: string) =>
		request<void>('DELETE', `/lanes/${enc(lane)}/keys/${enc(id)}`),

	audit: (
		lane: string,
		filter: { machine?: string; action?: string; actor?: string; before?: number; limit?: number }
	) => request<AuditEntry[]>('GET', `/lanes/${enc(lane)}/audit${queryString(filter)}`),

	projects: (lane: string) => request<ProjectSummary[]>('GET', `/lanes/${enc(lane)}/projects`),
	project: (lane: string, ref: string) =>
		request<Project>('GET', `/lanes/${enc(lane)}/projects/${enc(ref)}`),
	createProject: (
		lane: string,
		body: { name: string; context?: string; locations?: ProjectLocation[] }
	) => request<Project>('POST', `/lanes/${enc(lane)}/projects`, body),
	/** Fields left out keep their value. With base_revision, a 409 means it changed meanwhile. */
	updateProject: (
		lane: string,
		id: string,
		body: { name?: string; context?: string; locations?: ProjectLocation[]; base_revision?: number }
	) => request<Project>('PATCH', `/lanes/${enc(lane)}/projects/${enc(id)}`, body),
	deleteProject: (lane: string, id: string) =>
		request<void>('DELETE', `/lanes/${enc(lane)}/projects/${enc(id)}`),
	projectRevisions: (lane: string, id: string) =>
		request<ProjectRevision[]>('GET', `/lanes/${enc(lane)}/projects/${enc(id)}/revisions`),

	todos: (
		lane: string,
		query: {
			project?: string;
			status?: string;
			priority?: string;
			tag?: string;
			q?: string;
			sort?: string;
			limit?: number;
			offset?: number;
		} = {}
	) => requestPage<Todo>(`/lanes/${enc(lane)}/todos`, query),
	todo: (lane: string, ref: string | number) =>
		request<TodoDetail>('GET', `/lanes/${enc(lane)}/todos/${enc(String(ref))}`),
	createTodo: (
		lane: string,
		body: {
			project_id?: string;
			title: string;
			body?: string;
			status?: TodoStatus;
			priority?: TodoPriority;
			tags?: string[];
			note?: string;
		}
	) => request<TodoDetail>('POST', `/lanes/${enc(lane)}/todos`, body),
	updateTodo: (
		lane: string,
		ref: string | number,
		body: {
			project_id?: string;
			title?: string;
			body?: string;
			status?: TodoStatus;
			priority?: TodoPriority;
			tags?: string[];
			note?: string;
			base_revision?: number;
		}
	) => request<TodoDetail>('PATCH', `/lanes/${enc(lane)}/todos/${enc(String(ref))}`, body),
	deleteTodo: (lane: string, ref: string | number) =>
		request<void>('DELETE', `/lanes/${enc(lane)}/todos/${enc(String(ref))}`),
	todoRevisions: (lane: string, ref: string | number) =>
		request<TodoRevision[]>('GET', `/lanes/${enc(lane)}/todos/${enc(String(ref))}/revisions`),
	addTodoNote: (lane: string, ref: string | number, body: { body: string; status?: TodoStatus }) =>
		request<TodoDetail>('POST', `/lanes/${enc(lane)}/todos/${enc(String(ref))}/notes`, body),
	deleteTodoNote: (lane: string, ref: string | number, noteId: string) =>
		request<void>('DELETE', `/lanes/${enc(lane)}/todos/${enc(String(ref))}/notes/${enc(noteId)}`)
};
