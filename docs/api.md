# Admin API

The management API is used by the web UI and the `lanesh lane` / `key` / `machine` commands. All endpoints are under `/api/v1`, accept and return JSON, and report errors as `{"error": "message"}`.

## Authentication

Either:

- `Authorization: Bearer <admin token>`, for scripts and the CLI, or
- the `lanesh_session` cookie set by `POST /api/v1/login`, used by the web UI.

Cross-origin, cookie-authenticated, state-changing requests are rejected.

| Method | Path | Description |
|---|---|---|
| `POST` | `/login` | Body `{"token": "<admin token>"}`. Sets an HttpOnly, `SameSite=Strict` session cookie (30 days). Rate limited per client. |
| `POST` | `/logout` | Ends the session. |
| `GET` | `/session` | `{"authenticated": bool, "version": "…"}`. Does not require authentication. |

## Instance

| Method | Path | Description |
|---|---|---|
| `GET` | `/info` | `version`, `commit`, `protocol`, `public_url`, `public_url_configured`, `data_dir`, `started_at`, `lanes`, `machines`, `online` |

## Lanes

| Method | Path | Description |
|---|---|---|
| `GET` | `/lanes` | List lanes with `machine_count` and `online_count`. |
| `POST` | `/lanes` | Body `{"name"}`. Returns `201` with the lane. |
| `GET` | `/lanes/{lane}` | One lane. |
| `PATCH` | `/lanes/{lane}` | Body `{"name"}`. |
| `DELETE` | `/lanes/{lane}` | Deletes the lane with its keys and memberships and disconnects its machines. |

## Machines

| Method | Path | Description |
|---|---|---|
| `GET` | `/lanes/{lane}/machines` | Machines with `online`, `connected_at`, `last_seen`, `joined_at`, `policy`, `skill_count`, `skills_hash` and the live `environment` (`os`, `arch`, `hostname`, `user`, `home`, `default_shell`, `shells`, `version`). |
| `PATCH` | `/lanes/{lane}/machines/{machine}` | Body `{"name"}`; `409` if another machine in the lane has that name. `{machine}` is a machine ID. |
| `DELETE` | `/lanes/{lane}/machines/{machine}` | Removes the machine from the lane and disconnects it. The machine must join again with a join key. |
| `GET` | `/lanes/{lane}/machines/{machine}/skills` | The skill index (`skills`, `shadowed`, `hash`), whether it is `live` or the last stored snapshot, and `updated_at`. |
| `GET` | `/lanes/{lane}/machines/{machine}/skills/{skill}?path=` | Without `path`: `SKILL.md`, the skill directory and its file tree (`files`). With `path`: that file (`content`, `encoding` `utf-8` or `base64`, `size`, `truncated`). `503` while the machine is offline. |
| `GET` | `/lanes/{lane}/skills` | Skills aggregated across the lane's machines, with `consistent: false` when copies differ. |

## Keys

| Method | Path | Description |
|---|---|---|
| `GET` | `/lanes/{lane}/keys` | Join and access keys: `kind`, `name`, `prefix`, `created_at`, `expires_at`, `last_used_at`, `revoked_at`, active keys first and then newest first. Tokens are never returned again. Query: `kind` (`join` or `access`), `status` (`active` or `inactive`, meaning revoked or expired), `limit` (max 200; without it every key is returned, `0` returns only the count) and `offset`. `X-Total-Count` gives the number of matching keys. |
| `POST` | `/lanes/{lane}/keys` | Body `{"kind": "join" \| "access", "name", "expires_in_days"?}`. Returns `201` with `{"key", "token"}`; the token is shown only here. |
| `DELETE` | `/lanes/{lane}/keys/{key}` | Revokes the key. |

## Projects

A project names where some work lives (`locations`: a machine and a path each) and what an agent should know about it (`context`, free Markdown up to 40 KB). `{project}` is a project ID or name.

| Method | Path | Description |
|---|---|---|
| `GET` | `/lanes/{lane}/projects` | Projects by name: `id`, `name`, `summary` (the first paragraph of the context), `locations` with `machine_name`, `online` and `removed` (when the machine left the lane), `todo_counts` (`active`, `open`, `in_progress`, `blocked`), `revision`, `updated_at`, `updated_by` (resolved actor name). |
| `POST` | `/lanes/{lane}/projects` | Body `{"name", "context"?, "locations"?: [{"machine_id", "path"}]}`. Returns `201` with the project. `409` if the lane has a project of that name (ignoring case). |
| `GET` | `/lanes/{lane}/projects/{project}` | The project (including `updated_by_name` and `todo_counts`), with each location checked on its machine now: `removed` if the machine left the lane, `info` (`resolved`, `real_path`, `exists`, `dir`, `git`, `branch`, `commit`, `worktree`, `agent_files`, `error`), or a `note` saying why it was not checked. |
| `PATCH` | `/lanes/{lane}/projects/{project}` | Body with any of `name`, `context`, `locations` (the whole list), and `base_revision`. Returns `409` if the new name collides with another project (ignoring case), or with the current `project` if `base_revision` is stale. |
| `DELETE` | `/lanes/{lane}/projects/{project}` | Deletes the project and its history. Any todos in the project remain unassigned in the lane inbox. Files on machines are not touched. |
| `GET` | `/lanes/{lane}/projects/{project}/revisions` | The last 20 revisions, newest first, each a full snapshot (`revision`, `name`, `context`, `locations`, `updated_at`, `updated_by`, `updated_by_name`). Restore one by sending its fields with `PATCH`. |

## Todos

A todo is a lane-numbered work item (`#1`, `#2`, …) optionally linked to a project, with a Markdown body (up to 40 KB), last-10 title/body revision snapshots, and chronological progress notes (up to 12 KB each; append-only for agents via MCP and the consumer API, while admins can delete individual notes via the admin API or web UI). `{todo}` is a todo number (e.g. `12`) or ID (`tdo_…`).

| Method | Path | Description |
|---|---|---|
| `GET` | `/lanes/{lane}/todos` | Lists todos matching optional query params: `project` (project ID/name or `none` for inbox), `status` (`active` default, `open`, `in_progress`, `blocked`, `done`, `canceled`, `closed`, `all`), `priority` (`high`, `normal`, `low`), `tag`, `q` (substring / `#number`), `sort` (`default`, `updated`, `newest`), `limit` (max 200; `0` returns count only) and `offset`. `X-Total-Count` reports matching count. |
| `POST` | `/lanes/{lane}/todos` | Body `{"title", "project_id"?, "body"?, "status"?, "priority"?, "tags"?, "note"?}`. Returns `201` with the created todo and notes. |
| `GET` | `/lanes/{lane}/todos/{todo}` | Returns the todo with resolved actor names, checklist counts, and chronological `notes`. |
| `PATCH` | `/lanes/{lane}/todos/{todo}` | Body with any of `project_id`, `title`, `body`, `status`, `priority`, `tags`, `note`, and `base_revision`. Returns `409` with the current `todo` when `base_revision` is stale. |
| `DELETE` | `/lanes/{lane}/todos/{todo}` | Permanently deletes the todo, its revisions, and its notes. |
| `GET` | `/lanes/{lane}/todos/{todo}/revisions` | The last 10 title/body revisions, newest first. Restore one by sending its `title` and `body` with `PATCH`. |
| `POST` | `/lanes/{lane}/todos/{todo}/notes` | Body `{"body", "status"?}`. Appends a progress note (without bumping `revision` unless `status` also changes) and returns `201` with the updated todo detail. |
| `DELETE` | `/lanes/{lane}/todos/{todo}/notes/{note}` | Deletes a single note from the todo. |

## Audit log

| Method | Path | Description |
|---|---|---|
| `GET` | `/lanes/{lane}/audit` | Newest first. Query: `machine`, `action`, `actor`, `before` (an entry ID: pass the last ID of a page to get the next one), `limit` (default 100, max 500). Entries include `actor_name` and `machine_name` when the actor or machine is a key or machine of the lane, including revoked keys and removed machines. |

Each entry has `id`, `time`, `lane_id`, `actor` (a key ID, a machine ID or `admin`), `action`, `machine_id`, `detail` and `result`. Actions:

| Action | Recorded when |
|---|---|
| `exec` | An agent starts a command (`command`, `cwd`, `skill`, `job_id`, `status`, `exit_code`) |
| `job.exited` | A command finishes (`job_id`, `command`, `exit_code`, `duration_ms`) |
| `job.write`, `job.kill` | An agent writes to (`job_id`, `bytes`, `close_stdin`) or stops (`job_id`, `signal`) a job |
| `file.read`, `file.write`, `file.edit`, `file.list`, `file.grep` | Inline file operations (`path`, `bytes`, `edits`, `entries`, `matches`) |
| `transfer` | A transfer between machines (`from_path`, `to_machine`, `to_path`, `bytes`, `files`) |
| `machine.join`, `machine.leave`, `machine.remove` | Membership changes |
| `key.create`, `key.revoke`, `lane.create`, `lane.delete` | Administrative changes |
| `project.create`, `project.update`, `project.delete` | Project changes by the admin or an agent (`name`, `revision`, `changes`) |
| `todo.create`, `todo.update`, `todo.note`, `todo.delete` | Todo changes and progress notes by the admin or an agent (`number`, `project`, `title`, `revision`, `changes`) |

Command output and file contents are never stored.

## Daemon and MCP endpoints

These are not part of the admin API but are listed for completeness:

| Method | Path | Authentication | Description |
|---|---|---|---|
| `POST` | `/lanes/{lane}/join` | join key | Registers a machine and returns its machine credential. |
| `GET` | `/lanes/{lane}/connect` | machine credential | Daemon WebSocket (control protocol, see the design document §6). |
| `DELETE` | `/lanes/{lane}/membership` | machine credential | A machine leaves the lane. |
| `GET`, `POST`, `DELETE` | `/lanes/{lane}/mcp` | access key (`Authorization: Bearer` or `?key=`) | MCP Streamable HTTP endpoint. Optional `X-Lanesh-Machine` header or `?machine=` names the agent's own machine. |
| `GET`, `POST` | `/lanes/{lane}/v1/*` | access key (`Authorization: Bearer`) | Stateless JSON consumer API used by the `lanesh` client CLI: `GET /machines`, `GET /machines/{m}/describe`, `GET /skills`, `POST /machines/{m}/skills/{read,grep}`, `POST /machines/{m}/exec`, `GET /machines/{m}/jobs`, `POST /machines/{m}/jobs/{job}/{read,write,kill}`, `POST /machines/{m}/files/{read,write,edit,list,grep}`, `POST /transfer`, `GET /projects` (includes `todo_counts`), `GET /projects/{project}`, `POST /projects/update` (`201` on create, `409` on stale revision or name conflict), `GET /todos`, `GET /todos/{todo}`, `POST /todos/update` (`201` on create, `409` on stale revision). |
| `POST`, `GET` | `/transfers/{id}/upload`, `/transfers/{id}/download` | one-time ticket | Transfer data streams. Uploads may be split into `?part=N` requests, each preceded by an empty `?part=N&wait=1`, the last one with `final=1`; `202` asks for a request again (see design §7). |
| `GET` | `/install.sh`, `/install.ps1` | none | Install scripts for the server's version. |
| `GET` | `/healthz` | none | `{"status": "ok", "version": "…"}` |
