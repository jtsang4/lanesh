import { api } from '../api';
import type { CreatedKey, Key, KeyKind, Lane, LaneSkill, Machine, ProjectSummary } from '../types';
import { app, onAppReset } from './app.svelte';
import { poll } from './poll';

export interface FreshKey {
	id: string;
	name: string;
	token: string;
}

/** Tokens created in this browser session, kept in memory only so snippets can use them. */
const revealed = new Map<string, Partial<Record<KeyKind, FreshKey>>>();

/**
 * Data for the lane being viewed. Machines are polled so status stays live.
 * Keys are paged by the keys page; the lane keeps only their count, and a
 * version that changes whenever the key lists may have.
 */
class LaneState {
	id = $state('');
	lane = $state.raw<Lane | null>(null);
	error = $state.raw<unknown>(null);
	machines = $state.raw<Machine[] | null>(null);
	machinesError = $state.raw<unknown>(null);
	skills = $state.raw<LaneSkill[] | null>(null);
	skillsError = $state.raw<unknown>(null);
	activeKeyCount = $state<number | null>(null);
	activeTodoCount = $state<number | null>(null);
	projects = $state.raw<ProjectSummary[] | null>(null);
	projectsError = $state.raw<unknown>(null);
	keysVersion = $state(0);
	todosVersion = $state(0);
	fresh = $state.raw<Partial<Record<KeyKind, FreshKey>>>({});

	onlineCount = $derived(this.machines?.filter((m) => m.online).length ?? 0);
	machineNames = $derived(new Map((this.machines ?? []).map((m) => [m.id, m.name])));

	#skillsSig: string | null = null;

	#clearData() {
		this.lane = null;
		this.error = null;
		this.machines = null;
		this.machinesError = null;
		this.skills = null;
		this.skillsError = null;
		this.activeKeyCount = null;
		this.activeTodoCount = null;
		this.projects = null;
		this.projectsError = null;
		this.#skillsSig = null;
	}

	/** Clears all in-memory lane data and revealed credentials (e.g. on logout or session expiry). */
	reset() {
		revealed.clear();
		this.id = '';
		this.#clearData();
		this.fresh = {};
	}

	/** Starts loading lane `id`. Returns a cleanup function that stops polling. */
	start(id: string): () => void {
		this.id = id;
		this.#clearData();
		this.fresh = revealed.get(id) ?? {};

		void this.loadLane();
		void this.loadMachines();
		void this.countKeys();
		void this.countTodos();
		void this.loadProjects();
		return poll(() => this.loadMachines(), 5000);
	}

	async loadLane() {
		const id = this.id;
		try {
			const lane = await api.lane(id);
			if (id !== this.id) return;
			this.lane = lane;
			this.error = null;
		} catch (err) {
			if (id === this.id) this.error = err;
		}
	}

	async loadMachines() {
		const id = this.id;
		try {
			const machines = await api.machines(id);
			if (id !== this.id) return;
			machines.sort((a, b) => Number(b.online) - Number(a.online) || a.name.localeCompare(b.name));
			this.machines = machines;
			this.machinesError = null;
			if (this.lane) {
				const online = machines.filter((m) => m.online).length;
				if (this.lane.machine_count !== machines.length || this.lane.online_count !== online) {
					this.lane = { ...this.lane, machine_count: machines.length, online_count: online };
				}
			}
			// Refetch the lane-wide skill list only when a machine's skill index changed.
			const sig = machines.map((m) => `${m.id}:${m.skills_hash}:${m.online}:${m.name}`).join('|');
			if (sig !== this.#skillsSig) {
				this.#skillsSig = sig;
				void this.loadSkills();
			}
		} catch (err) {
			if (id === this.id) this.machinesError = err;
		}
	}

	async loadSkills() {
		const id = this.id;
		try {
			const skills = await api.laneSkills(id);
			if (id !== this.id) return;
			this.skills = skills;
			this.skillsError = null;
		} catch (err) {
			if (id === this.id) this.skillsError = err;
		}
	}

	async loadProjects() {
		const id = this.id;
		try {
			const projects = await api.projects(id);
			if (id !== this.id) return;
			this.projects = projects;
			this.projectsError = null;
		} catch (err) {
			if (id === this.id) this.projectsError = err;
		}
	}

	async countKeys() {
		const id = this.id;
		try {
			const page = await api.keys(id, { status: 'active', limit: 0 });
			if (id === this.id) this.activeKeyCount = page.total;
		} catch {
			// The count is decoration; the keys page reports errors.
		}
	}

	async countTodos() {
		const id = this.id;
		try {
			const page = await api.todos(id, { status: 'active', limit: 0 });
			if (id === this.id) this.activeTodoCount = page.total;
		} catch {
			// The count is decoration; the todos page reports errors.
		}
	}

	/** Refreshes the active todo count and project todo counts. */
	todosChanged() {
		this.todosVersion++;
		void this.countTodos();
		void this.loadProjects();
	}

	/** Refreshes the key count and tells key lists to reload. */
	keysChanged() {
		this.keysVersion++;
		void this.countKeys();
	}

	async createKey(kind: KeyKind, name: string, days?: number): Promise<CreatedKey> {
		const id = this.id;
		const created = await api.createKey(id, kind, name, days);
		const entry = {
			...revealed.get(id),
			[kind]: { id: created.key.id, name: created.key.name, token: created.token }
		};
		if (this.id !== '') revealed.set(id, entry);
		if (this.id === id) {
			this.fresh = entry;
			this.keysChanged();
		}
		return created;
	}

	async revokeKey(key: Key) {
		const id = this.id;
		await api.revokeKey(id, key.id);
		const current = revealed.get(id);
		if (current?.[key.kind]?.id === key.id) {
			const entry = { ...current };
			delete entry[key.kind];
			if (this.id !== '') revealed.set(id, entry);
			if (this.id === id) this.fresh = entry;
		}
		if (this.id === id) this.keysChanged();
	}

	async rename(name: string) {
		const id = this.id;
		const lane = await api.renameLane(id, name);
		if (this.id === id) this.lane = lane;
		app.patchLane(lane);
	}

	async renameMachine(machineId: string, name: string) {
		const id = this.id;
		const res = await api.renameMachine(id, machineId, name);
		if (this.id === id) {
			if (this.machines) {
				this.machines = this.machines.map((m) =>
					m.id === machineId ? { ...m, name: res.name } : m
				);
			}
			void this.loadSkills();
		}
		return res.name;
	}

	async removeMachine(machineId: string) {
		const id = this.id;
		await api.removeMachine(id, machineId);
		if (this.id === id) {
			if (this.machines) this.machines = this.machines.filter((m) => m.id !== machineId);
			void this.loadSkills();
		}
		void app.refreshLanes().catch(() => {});
	}
}

export const lane = new LaneState();

onAppReset(() => lane.reset());
