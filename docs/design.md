# Lanesh 设计文档

> 状态：现行设计（与代码同步维护）
> 范围：本文档定义 Lanesh 的目标、架构、协议、接口、部署与发布方式，作为实现的单一事实来源。

## 1. 概述

### 1.1 Lanesh 是什么

Lanesh 把分散在多台机器上的 Agent skill、执行环境与共享项目上下文，通过一个自托管的中心服务和一个 HTTP MCP 端点，聚合成 Agent 可以发现、按需加载和调度的统一资源池。

- 中心服务上可以创建多个 **Lane**。每个 Lane 是一组互相信任的机器。
- 每台机器运行 Lanesh 守护进程并加入一个或多个 Lane，把本机的全局 skill 和执行能力提供给 Lane。
- 任意 Agent 只要在 MCP 配置里填上 Lane 的 MCP URL 和凭证，就能：
  - 查看 Lane 中有哪些机器
  - 了解某台机器的环境和已安装的全局 skill，或跨机器快速检索 skill
  - 按需读取与搜索 skill 的 `SKILL.md` 及其附属文件
  - 在指定机器上执行命令、读写文件、在机器之间传输文件
  - 读取与更新 Lane 内的项目上下文与待办事项（Todo），并实时检查各项目位置的状态（路径存在性、Git 分支/worktree、`AGENTS.md` / `CLAUDE.md`）

### 1.2 要解决的问题

- Agent 的能力被限制在它所在的那台机器上。skill 分散在不同机器，各机器上的工具、凭证、网络权限和硬件也不同，在 A 机器上运行的 Agent 看不到也用不了 B 机器的能力。
- 复制 skill 会带来同步和版本不一致问题；逐台配置 SSH 成本高，而且 Agent 无法感知远端有什么能力。
- 需要在不一次性塞满上下文的前提下，保留 skill 的渐进加载方式：先看描述，再读 `SKILL.md`，再按需读附属文件。

### 1.3 设计原则

- **轻量可接入**：只消费的机器什么都不用装；提供能力的机器一条命令即可加入，并以后台服务方式常驻。
- **提供方自主**：一台机器开放什么能力，由该机器本地的配置决定，消费方无法越权。
- **凭证即角色**：角色由所持凭证决定，不由连接参数自行声明。
- **控制面与数据面分离**：命令和元数据走 WebSocket 控制通道，文件内容走独立的 HTTP 数据流。
- **自托管优先**：单二进制或容器镜像部署，只依赖一个 SQLite 文件。
- **不侵入本地 skill 目录**：Lanesh 只读取 `~/.agents/skills` 和 `~/.claude/skills`，从不向任何本地 skill 目录写入内容，包括为远程 skill 生成本地占位或镜像。远程 skill 只通过 MCP 工具呈现给 Agent。

### 1.4 v1 范围

包含：

- 中心服务：Lane、凭证、机器注册、项目与修订历史、MCP 端点、审计日志、Web 管理界面
- 守护进程：skill 发现与搜索、命令执行（含后台任务）、文件读写、路径检查、跨机器分段压缩传输
- 后台服务安装与管理，自动升级
- 平台：macOS、Linux、Windows（amd64 / arm64）
- 分发：GitHub Releases 二进制、npm 包 `lanesh`、GHCR 容器镜像

v1 不包含（见 §16 路线图）：

- PTY / 交互式终端（接口预留）
- 远程 MCP connector 所需的 OAuth
- 多用户与租户体系（每个人部署自己的实例）
- Web 终端
- 端到端加密、点对点直连传输

## 2. 术语

| 术语 | 含义 |
|---|---|
| **Server** | 自托管的中心服务。负责鉴权、路由、MCP 端点、Web 管理界面和持久化 |
| **Lane** | 一组互相信任的机器的逻辑分组，也是 MCP 的作用域。一个 Server 上可以有多个 Lane |
| **Machine** | 运行 Lanesh 守护进程的机器。一台机器可以同时加入多个 Lane |
| **Daemon** | 机器上的 Lanesh 守护进程（`lanesh daemon`），以当前用户身份作为后台服务运行 |
| **Consumer** | 通过 MCP 调用 Lane 能力的 Agent |
| **Admin token** | 实例管理员凭证，用于管理 Lane 和发放凭证 |
| **Join key** | Lane 级凭证，用于让新机器加入 Lane |
| **Machine credential** | 机器加入成功后由 Server 签发的专属凭证，守护进程之后用它连接 |
| **Access key** | Lane 级凭证，Agent 用它调用该 Lane 的 MCP 端点 |
| **Briefing** | `describe_machine` 返回的简报令牌，用于 `exec` 与 skill 工具（`read_skill`、带 `skill` 的 `grep`） |
| **Project** | Lane 内的项目记录：包含工作所在的机器与路径（Locations），以及面向 Agent 的 Markdown 说明（Context）和修订历史 |
| **Todo** | Lane 内按序号递增（`#1`、`#2`…）的待推进工作项，可归属项目或放在 Lane 收件箱，含 Markdown 方案正文、标题/正文修订历史与时间线进展记录 |

## 3. 架构

```
                       ┌────────────────────────── Server ──────────────────────────┐
 Agent ──HTTP (MCP)──▶ │  /lanes/{lane}/mcp      MCP 端点（Streamable HTTP）          │
                       │  /lanes/{lane}/connect  守护进程 WebSocket 接入              │ ◀──WS── Machine A (daemon)
 Browser ─────────────▶│  /api/v1/*  /           管理 API 与 Web UI                   │ ◀──WS── Machine B (daemon)
                       │  /transfers/{id}/*      文件传输数据流                        │ ◀──HTTP─ (传输时)
                       │  SQLite (/data)         Lane / 凭证 / 机器 / 项目 / 审计      │
                       └─────────────────────────────────────────────────────────────┘
```

- **控制通道**：守护进程主动向 Server 建立 WebSocket 长连接（每个 Lane 成员关系一条），因此位于 NAT 或内网中的机器也能加入。Server 通过这条连接向机器下发请求并接收结果。
- **数据通道**：文件传输时，源机器和目标机器分别对 Server 发起独立的 HTTP 请求，Server 在两者之间流式转发，不落盘。这样大文件传输不会阻塞控制通道上的命令。
- **MCP 端点**：由 Server 直接以 Streamable HTTP 提供。消费方不需要安装任何东西。
- **状态**：连接、MCP 会话、任务路由等运行态数据都在 Server 内存中；Lane、凭证、机器、项目与修订历史、审计日志、skill 索引快照与历史版本持久化在 SQLite。
- **单实例**：由于连接状态在内存里，Server 只支持单实例运行。对个人自托管场景这不是问题。

### 3.1 角色组合

角色由“跑什么”和“持有什么凭证”决定，不需要额外的角色参数：

| 机器的用途 | 需要做的事 |
|---|---|
| 只消费 | 在 Agent 的 MCP 配置中填 MCP URL 和 access key |
| 只提供 | 运行守护进程加入 Lane |
| 两者兼有 | 两者都做 |

注意：跨机器传输的目标必须是 Lane 中的机器。只消费、未运行守护进程的机器无法作为 `transfer` 的目标。

### 3.2 长连接的资源开销

在 Go 中，一条空闲的 WebSocket 连接大约占用几十 KB 内存，外加心跳流量。个人规模（几十台机器）总开销可以忽略。相比之下，轮询方案要么延迟高，要么空转请求更多，所以选择长连接。

Server 真正的开销是文件传输时转发的带宽，通过控制面与数据面分离、流式转发、大小限制来控制。

## 4. 身份、凭证与权限

### 4.1 凭证

| 凭证 | 前缀 | 作用域 | 来源 | 用途 |
|---|---|---|---|---|
| Admin token | `lsa_` | 实例 | 部署时通过环境变量 `LANESH_ADMIN_TOKEN` 设置；未设置时首次启动自动生成并打印到日志（只打印一次） | 管理 API、Web UI 登录 |
| Join key | `lsj_` | Lane | Admin 发放，可有多个，可设过期时间 | 新机器加入 Lane |
| Machine credential | `lsm_` | 机器 × Lane | 加入成功时由 Server 签发 | 守护进程连接 Lane |
| Access key | `lsk_` | Lane | Admin 发放，可有多个（建议每个 Agent 或每台机器一个） | 调用 MCP |

- 所有凭证均为高熵随机串。Server 只存哈希，并用常量时间比较。明文只在创建时显示一次。
- 带前缀便于识别，也便于被密钥扫描工具发现。
- 凭证优先通过 `Authorization: Bearer <token>` 传递。仅当某些客户端不支持自定义 header 时，才允许使用 URL 参数 `?key=`；Server 和审计日志都不得记录完整 URL 中的凭证。
- 任意凭证都可以单独吊销。吊销 machine credential 会立即断开该机器在该 Lane 的连接；吊销 join key 不影响已加入的机器。
- 删除 Lane 时，断开该 Lane 下的所有连接并作废其全部凭证。

### 4.2 加入流程

```
lanesh join https://lanesh.example.com/lanes/<lane-id> --key lsj_xxx [--name my-mac] [--no-exec]
```

1. 守护进程用 join key 调用 `POST /lanes/{lane}/join`，提交机器 ID、名称、系统信息；如果本机已经持有该 Lane 的 machine credential，一并提交作为证明。
2. Server 校验 join key，在该 Lane 中登记机器，并签发新的 machine credential。如果这台机器在该 Lane 中已有生效的成员关系，必须提交当前凭证才能重新加入（凭证随之轮换），否则返回 `409`。这样仅凭 join key 无法冒用已有机器的 ID 接管它；被管理员移除的机器可以用 join key 重新加入。
3. 守护进程把 machine credential 保存到本地凭证文件（权限 0600），之后用它建立 WebSocket 连接。
4. 如果还没安装后台服务，则安装并启动（见 §11）。

### 4.3 机器身份

- 首次运行时生成一个全局唯一的机器 ID，保存在 `~/.lanesh/machine-id`。重连、重装守护进程都沿用同一个 ID。
- 显示名默认取主机名，可以修改。同一 Lane 内名称冲突时，Server 自动追加后缀。名称不能以 `mch_` 开头，避免和机器 ID 混淆。
- MCP 工具里的 `machine` 参数同时接受机器名和机器 ID，ID 优先匹配。
- 机器上报的系统信息和 skill 快照按 `(Lane, 机器)` 分别保存，一个 Lane 无法影响另一个 Lane 看到的内容。
- 一台机器可以加入多个 Lane，这些 Lane 可以在不同的 Server 上。每个成员关系各有一个 machine credential 和一条 WebSocket 连接。

### 4.4 提供方策略

机器本地的配置决定它向 Lane 开放什么，消费方无法越权：

```toml
# ~/.lanesh/config.toml
[policy]
expose_skills = true   # 是否开放 skill 列表与读取
allow_exec = true      # 是否开放执行与通用文件操作（exec、read_file、edit_file、list_dir、grep、transfer）
```

- `allow_exec` 默认为 `true`。`lanesh join` 时会明确提示风险，`--no-exec` 可在加入时关闭。
- `allow_exec` 同时管控通用文件读写和传输，因为能任意写文件就等同于能执行命令。
- 策略也可以按 Lane 覆盖（在对应 `[[lanes]]` 条目下配置 `[lanes.policy]`）。
- `describe_machine` 会返回当前生效的策略，让 Agent 知道这台机器能做什么。

## 5. 守护进程

### 5.1 本地目录

```
~/.lanesh/                 # Windows: %USERPROFILE%\.lanesh；可用 LANESH_HOME 覆盖
  bin/lanesh[.exe]         # 受管二进制，后台服务从这里运行
  config.toml              # 机器名、策略、更新设置、已加入的 Lane
  credentials.toml         # machine credential（0600）
  admin.toml               # `lanesh admin login` 保存的管理员凭证（0600）
  machine-id
  daemon.lock              # 守护进程单实例锁文件
  state.json               # 守护进程运行态，供 `lanesh status` / `doctor` 读取
  logs/daemon.log
  logs/audit.log           # 本机执行与文件操作的审计记录
```

### 5.2 skill 发现

- 扫描目录（按优先级从高到低）：
  1. `~/.agents/skills`
  2. `~/.claude/skills`
- 每个子目录中包含 `SKILL.md` 的视为一个 skill。从 `SKILL.md` 的 YAML frontmatter 读取 `name` 和 `description`；没有 `name` 时用目录名。
- **去重**：同名 skill 只保留优先级最高的一个（`~/.agents/skills` 优先），被覆盖的记入 `shadowed` 列表。
- 跟随符号链接（常见做法是 `~/.claude/skills/*` 链接到 `~/.agents/skills/*`）。真实路径相同的条目自然合并。
- 为每个 skill 计算内容哈希（基于目录内所有文件的相对路径与内容），用于判断不同机器上的同名 skill 是否一致。
- 用文件系统监听维护索引。索引变化时，通过控制通道推送 `skills.changed` 事件，Server 更新内存索引和 SQLite 快照。监听失效时退化为定期重新扫描。

### 5.3 命令执行

**执行环境**

- 以守护进程所属用户身份执行，不提权。
- **Unix 环境变量**：系统服务启动的进程 PATH 很精简，通过 nvm、brew、pipx 等安装的命令都找不到。守护进程启动时会以登录 + 交互方式运行用户默认 shell（`$SHELL -l -i -c` 输出 `env -0`，带超时），把得到的环境缓存下来作为执行环境；`lanesh doctor --refresh-env` 可以手动刷新。执行时用 `$SHELL -c '<command>'` 并注入该环境。
- **Windows shell**：默认 shell 优先 `pwsh`，没有则用 `powershell.exe`；也可以通过参数显式指定 `cmd`。
- **Windows 编码**：中文等非 UTF-8 系统的控制台默认使用本地代码页（例如 936/GBK）。执行 PowerShell 时设置 UTF-8 输出编码，执行 cmd 时先 `chcp 65001`；如果输出仍然不是合法 UTF-8，再按系统 ANSI 代码页解码。返回给 Agent 的统一是 UTF-8。
- **进程树管理**：Unix 使用独立进程组，终止时向整个进程组发信号；Windows 使用带 `KILL_ON_JOB_CLOSE` 的 Job Object。确保终止任务时不会留下孤儿进程。

**任务模型**

- 每次 `exec` 都创建一个任务（job），分配不可猜测的 `job_id`。
- `exec` 在 `timeout_ms`（等待时长，默认 30 秒，可调）内结束时，直接返回退出码和输出；超时仍未结束时，返回 `status: running` 和 `job_id`，任务转入后台继续运行。
- `background: true` 时立即返回 `job_id`。
- 输出写入每个任务独立的环形缓冲（stdout 和 stderr 分开，默认上限各 16MB），超出部分丢弃最早的内容并标记。任务结束后保留一段时间（默认 1 小时）供读取。
- 返回给 Agent 的输出有内联上限（stdout 与 stderr 合并默认 8,000 字节且受宽字符 token 预算约束，按换行符边界保留头部和尾部，避开主流客户端约 10 KB 落盘线导致的双重截断；省略量小于 256 字节时不截断），省略处写明省略字节区间、已展示尾部区间以及可直接执行的 `job_read` 参数。`job.read` 的 runner 默认上限为 20 KiB，MCP `job_read` 默认 8 KiB，CLI `lanesh exec` / `lanesh jobs read` 默认请求 64 KiB 分块；支持 `stream: "both"` 同次读取双流、负 `offset` 读流末尾、`wait_until: "output" | "idle" | "exit"`（含 300ms 聚包窗口）及 `match` 正则唤醒，`wait_ms` 上限 60 秒以安全低于反向代理超时。
- 任务记录发起它的 access key（`owner`）。`job_list` 默认只列出当前 access key 正在运行的任务（按需传 `include_finished` / `limit` / `all` 查看历史或其他 key 的任务），命令摘要折叠为单行。
- 任务按 Lane 隔离：一个 Lane 发起的任务，只能在同一个 Lane 里读取、写入和终止。
- 前台执行（未设置 `background`）在写完可选的 `stdin` 后立即关闭标准输入，避免命令等待输入而挂起；`background: true` 时保持标准输入打开，供控制协议 `job.write` 与消费侧 CLI `lanesh jobs write` 使用。
- 守护进程重启时，所有正在运行的任务都会被终止。

**PTY 预留**

- 执行层当前为具体的 `runner.Manager`（`internal/runner/runner.go`），v1 只提供管道实现（stdin / stdout / stderr）。
- 控制协议的 `exec.start` 保留 `pty` 字段，v1 传 `true` 时返回 `unsupported` 错误；MCP 的 `exec` 在支持之前不暴露这个参数，以免占用上下文。
- 后续实现 PTY（Unix 用 pty，Windows 用 ConPTY）时不需要修改协议的整体结构。

### 5.4 文件操作

- `read_file` / `edit_file` / `list_dir` / `grep`（以及协议层的 `file.write`）通过控制通道内联传输，适合文本、目录检索与小文件，文本内联上限默认 1MB（超过时提示改用 `transfer`）。
- `read_file` 支持按行号范围读取（`start_line` / `end_line`）或按字节分页（`offset` / `limit`）；遇到常见图片格式（PNG / JPEG / WebP / GIF）且体积不超过 4MB 时，直接以 MCP 原生 `ImageContent` 返回给多模态 Agent；其他二进制内容使用 `base64` 编码。
- `edit_file` 统一承担精准修改与整文件写入：
  - 传入 `old_text` / `new_text` 或 `edits` 数组时，对 UTF-8 文本文件执行单段或批量原子局部替换（每段 `old_text` 必须恰好匹配一次，任一段失败不改磁盘），保留原文件权限位并原子替换，返回精简 unified diff。
  - 传入 `content` 时，自动创建父目录并原子写入整个文件（默认不覆盖已存在文件，传 `overwrite: true` 时覆盖）。控制协议与消费侧 CLI（`lanesh write`）继续保留 `file.write` 方法（含 `encoding`、`mode` 等参数）。
- `list_dir` 返回紧凑目录树（跳过 `.git`、`node_modules`、`__pycache__`、`.venv` 等噪音目录，默认跳过隐藏项与最多 4 层、500 条目）；`grep` 在机器端搜索文本文件（支持字面量、Go 正则与文件名 `glob` 过滤；传 `skill` 时限定在 skill 目录内搜索且仅要求 `expose_skills`）。
- 路径支持 `~` 展开，相对路径以用户 home 为基准。

## 6. 控制协议

### 6.1 连接

- 端点：`GET /lanes/{lane}/connect`，`Authorization: Bearer <machine credential>`，升级为 WebSocket。
- 消息使用 JSON 文本帧，信封格式：

```json
{ "id": "req-123", "type": "exec.start", "payload": { } }
```

- 消息类型分为四类：
  - **请求 / 响应**：`type` 为方法名，响应的 `type` 为 `result` 或 `error`，并携带相同的 `id`
  - **事件**：由守护进程主动推送，例如 `skills.changed`、`job.exited`
  - **取消**：`cancel`，携带要取消的请求 `id`
  - **心跳**：使用 WebSocket ping/pong 帧

### 6.2 握手

连接建立后，守护进程首先发送 `hello`：

```json
{
  "type": "hello",
  "payload": {
    "protocol": 1,
    "version": "1.2.3",
    "machine_id": "…",
    "name": "my-mac",
    "os": "darwin", "arch": "arm64",
    "policy": { "expose_skills": true, "allow_exec": true },
    "features": ["transfer.parts", "transfer.gzip"]
  }
}
```

`features` 列出守护进程支持的可选能力。Server 只对声明了某项能力的守护进程使用它，旧守护进程不发送这个字段，继续按原来的方式工作。

Server 回复 `welcome`，包含 Server 版本、协议版本范围和 Lane 信息；不兼容时回复 `error`，并在必要时提示升级。

### 6.3 版本与兼容

- 产品版本遵循语义化版本；协议版本是一个整数。Server 声明自己接受的协议版本范围 `[min, max]`。
- 在同一个协议版本内，所有变更都必须是加法式的（只新增字段和方法），这样 Server 能够接受比自己新的守护进程。
- 守护进程收到 `welcome` 后执行自动升级判断（见 §11.4）。
- 同一协议版本内新增、需要两端配合的行为，用 `hello.features` 中的能力名协商，不按产品版本号判断。

### 6.4 心跳、超时与重连

- 心跳间隔 20 秒，单次 ping 超时 15 秒（最坏约 35 秒摘除失联或休眠节点，显著低于 Traefik、Cloudflare 等约 60–100 秒的代理空闲/源站超时）。
- Server 对所有派发给守护进程的 RPC 按方法设置服务端超时（`describe`/`stat`/`path.inspect` 20 秒，常规文件与任务操作 30 秒，`grep` 45 秒，`exec`/`job_read` 按请求等待时间另加 15 秒余量），避免单个休眠或等待系统隐私授权的节点拖死整条 MCP HTTP 连接。
- 断线后按指数退避重连（1 秒起，最大 60 秒，带随机抖动）。
- Server 侧记录机器的在线状态和最后在线时间。机器离线后在列表中显示为离线，不会消失。

### 6.5 方法

| 方法 | 方向 | 说明 |
|---|---|---|
| `machine.describe` | Server → Daemon | 返回环境信息、策略和 skill 索引 |
| `skill.read` | Server → Daemon | 读取 skill 目录内的文件、目录列表或文件树 |
| `skill.grep` | Server → Daemon | 在 skill 的文本文件中搜索 |
| `exec.start` | Server → Daemon | 启动任务 |
| `job.read` / `job.write` / `job.kill` / `job.list` | Server → Daemon | 任务操作 |
| `file.read` / `file.write` / `file.edit` / `file.list` / `file.grep` | Server → Daemon | 内联文件读写、原子局部编辑、目录树列举与文本检索 |
| `file.stat` | Server → Daemon | 查询路径是否存在、是否为目录与大小（用于传输前检查） |
| `path.inspect` | Server → Daemon | 批量检查项目位置的存在性、Git 分支/worktree 与 `AGENTS.md` / `CLAUDE.md` |
| `transfer.send` / `transfer.receive` | Server → Daemon | 指示守护进程向数据通道上传或从中下载 |
| `skills.changed` | Daemon → Server | 推送 skill 索引变更 |
| `job.exited` | Daemon → Server | 任务结束通知（用于审计） |

## 7. 文件传输

```
transfer(from=A, from_path, to=B, to_path)

Server ──transfer.send(ticket)──▶ A ──POST /transfers/{id}/upload?part=N──▶ Server ──┐ 内存队列（两个分段）
Server ──transfer.receive(ticket)─▶ B ◀──GET /transfers/{id}/download─────── Server ◀┘
```

1. Server 校验两台机器的策略，创建传输记录，生成一次性 ticket。
2. 通过控制通道分别通知源机器和目标机器。
3. 源机器上传，目标机器下载，两者都用 ticket 鉴权。Server 在内存中转发，不落盘；中间最多缓冲两个分段。
4. 任一方在超时时间内没有连上，传输失败并通知另一方。
5. 目录传输时打成 tar 流（Go `archive/tar`），保留相对路径和 Unix 权限位；在 Windows 上对权限位做近似处理。
6. 目标机器的 `files.Unpack` 先写入临时路径，读完并确认结束标记后在本地原子替换目标路径；随后 Server 比较源端与目标端对未压缩 tar 流计算的 sha256，校验传输流完整性。`overwrite` 默认为 `false`。
7. tar 流以一个 PAX 全局头作为结束标记，普通文件无法伪造它。接收方只有读到结束标记才会替换目标路径；上传中途失败时 Server 会中断下载流。这样被截断的传输不会覆盖目标路径原有的内容。
8. 返回文件总字节数、文件数和传输流的 sha256。
9. 源和目标可以是同一台机器，同样经由 Server 中转。
10. **分段上传**：Cloudflare 等代理限制单个请求体的大小（Cloudflare Free / Pro 为 100MB），超过时直接返回 413。源机器声明了 `transfer.parts` 时，Server 在 `transfer.send` 中给出 `part_bytes`（`LANESH_TRANSFER_PART_BYTES`，默认 16 MiB，范围 64 KiB 到 1 GiB），源机器把上传流切成多个请求。下载是响应体，不受这类限制，仍是一个请求。
    - 请求依次为 `POST …/upload?part=0`、`?part=1`……每个请求体不超过 `part_bytes`，最后一个分段带 `final=1`。源机器预读一个字节来判断哪个是最后一个分段，这样目标机器可能已经写入文件之后，不会再有额外的请求。
    - 源机器先把分段读进内存（缓冲区随数据增长）再发送，请求带 `Content-Length`。Server 也先完整读取一个分段，再放进转发队列（每个传输同时只读取一个分段：并发的请求最多等 30 秒，仍然轮不到就得到 202，等读取权和等队列空间共用这 30 秒；读取一个分段的时间有上限（至少 10 分钟，并且够 32 KiB/s 读完一个分段），无声断开的连接不会一直占着），所以中途断开的请求不会影响流：Server 按 202 应答，源机器重发；连续 5 个分段被截断时传输失败。除最后一个外，每个分段都恰好是 `part_bytes` 字节，最后一个也不会是空的；不符合的分段视为被截断（例如请求体被代理丢掉）。
    - Server 为每个传输保留一个能容纳两个分段的转发队列，一个分段上传时，上一个分段可以同时下载。每个分段之前，源机器先发一个空的 `?part=N&wait=1`，Server 等到队列放得下一个完整分段再返回 204，源机器随后读取并发送分段，分段请求因此不需要等待。等待请求在读取分段之前发出，Server 由此立即知道源机器已经连上，不会因为第一个分段读得慢（慢速磁盘、大量小文件）而触发连接超时。目标机器比源机器慢时，等待请求最多等 30 秒，仍然放不下就返回 202，源机器再发一次等待请求；分段请求遇到队列满（正常情况下不会发生）同样等最多 30 秒后返回 202，不接收这个分段。这样任何请求都不会接近 Cloudflare 要求源站在 100 秒内响应的限制，慢的目标机器既不会让传输超时，也不会让源机器重复上传分段。“稍后再发”用 202 而不是 5xx 表示，可以通过会替换错误页面的代理。
    - 下载的响应头在建立时立即发出。目标机器按分段收到数据，两个分段之间可能没有数据；源机器上传一个分段的时间不应超过前置代理的空闲超时（Cloudflare 为 100 秒，16 MiB 的分段对应约 170 KB/s），更慢的源机器应调小 `LANESH_TRANSFER_PART_BYTES`。
    - 重发总是安全的：序号小于下一个期望序号的分段视为重发，直接返回成功、不重复写入；传输已失败时如实返回失败。序号跳跃让整个传输失败；结束后再到达的新分段返回 409，不影响已完成的传输。
    - 源机器收到 202 时一直重发，直到传输结束；遇到网络错误和代理错误（408、429、500、502–504、Cloudflare 520–527）时重试，连续失败最多 7 次，间隔 1、2、4、8、16、30、30 秒（共约 90 秒，足以撑过代理或网络的短暂中断）；任何一次正常应答都会重新计数。等待请求等响应头最多 2 分钟；分段请求整体有时限（至少 12 分钟，并且够 32 KiB/s 发完一个分段），连接无声断开时也会变成可重试的错误。Lanesh 返回的其他错误表示传输已失败，不重试；证书不受信任、域名不存在这类重试无法解决的网络错误也不重试。
    - 最后一个分段重试后仍然没有得到应答时（可能已经送达，只是应答丢了），源机器照常返回文件数和校验和。源机器返回后，Server 检查流是否已经完整到达（先等正在读取的分段，再给可能还在代理手里的最后一个分段 30 秒），没有到达就让传输失败，到达了就照常比较两端的校验和。
    - 不带 `part` 的请求是整条流，供旧守护进程使用。
11. **压缩**：两台机器都声明了 `transfer.gzip`、没有设置 `LANESH_TRANSFER_MAX_BYTES`、也没有用 `LANESH_TRANSFER_GZIP=false` 关闭压缩时，Server 在两端的参数中给出 `encoding: "gzip"`。设置了上限时不压缩，这样上限同时约束目标机器写入的字节数，不会被高压缩比的数据绕过。源机器用 gzip（最快档）压缩 tar 流，目标机器解压后再解包；Server 只转发字节，不解压。sha256 仍然针对未压缩的 tar 流计算，两端可以直接比较。
12. 上传失败时，守护进程只引用 Lanesh 自己的 JSON 错误信息；代理返回的 HTML 页面不原样引用。代理返回 413 时，分段上传提示调低 `LANESH_TRANSFER_PART_BYTES`，整条上传提示升级 Server；分段上传遇到代理超时（504、Cloudflare 524）时同样提示调低分段。

每个 Lane 同时最多运行 8 个传输，超出时返回错误，请稍后再试；这同时限定了传输缓冲占用的内存。

单次传输大小上限可通过 `LANESH_TRANSFER_MAX_BYTES` 配置，按经过 Server 的上传字节计算，跨所有分段累计（设置上限后传输不压缩，见第 11 条）。

## 8. MCP 接口

### 8.1 端点与鉴权

- 端点：`https://<server>/lanes/{lane}/mcp`，使用 Streamable HTTP 传输。
- 鉴权：`Authorization: Bearer <access key>`，或者在不支持 header 的客户端中使用 `?key=`。
- 可选标识本机：`X-Lanesh-Machine: <machine>` 或 `?machine=<machine>`。如果 Agent 所在的机器本身也在 Lane 中，`list_machines` 会把它标记为 `(you)`，帮助 Agent 区分本地和远程。
- SSE 心跳：客户端用 GET 打开的独立事件流平时几乎没有消息，前置代理会按空闲超时把它断开（Cloudflare 约 100 秒）。部分客户端（例如使用官方 Go SDK 的 Antigravity）在事件流连续 5 次重连都没有收到新事件后，会放弃整个会话，之后所有工具调用都会失败。因此，响应以 200 和 `text/event-stream` 开始之后，Server 每 20 秒在流里写一行 SSE 注释 `: keepalive`，与守护进程心跳的间隔相同（§6.4）。客户端会忽略注释行。心跳和事件写入共用一把锁，不会把一个事件拆开；在 SDK 写出响应头之前不发送心跳，因此不会影响它选择的状态码。没有使用 SDK 的 `KeepAlive`：它发送的是需要客户端应答的 JSON-RPC ping，不应答的客户端会被关闭会话；Server 也没有配置事件存储，ping 事件不带 ID，同样不能让客户端的重连计数归零。心跳只能防止空闲断开，事件流因为网络中断等其他原因断开时，仍然会计入客户端的重连次数。

Claude Code 配置示例：

```bash
claude mcp add --scope user --transport http lanesh https://lanesh.example.com/lanes/<lane-id>/mcp \
  --header "Authorization: Bearer lsk_xxx"
```

Web UI 会为常见客户端生成可以直接复制的配置。

### 8.2 Server instructions

`instructions` 按 Lane 动态生成（`internal/mcp/briefing.go` 中的 `Instructions`），每次建立 MCP 连接时根据 Lane 的当前状态生成：

- **前 512 字符**是使用流程：`describe_machine` 查看环境、skill 并拿到简报令牌（用于 `exec` 和 skill 工具；省略 `briefing` 可一步返回简报）、纯文件工具（`read_file`、`edit_file`、`list_dir`、路径 `grep`、`transfer`）只需 `machine`、在 skill 所在的机器上执行脚本、每个结果都以结束标记收尾（见 §8.3）。OpenAI 建议把关键信息放在 instructions 的前 512 字符。
- **其后**是连接时 Lane 内容的概览：机器清单（名称、系统/架构、默认 shell、skill 数量、是否禁止执行、是否离线），以及一行项目名称（最多 300 字符）。instructions 只介绍有哪些东西，细节由 Agent 调用工具获取，不往里塞更多内容。
- **总长度不超过 2,000 字符**。Claude Code 只保留每个服务 instructions 的前 2,048 字符；机器太多时，清单末尾改为"还有 N 台，请调用 `list_machines`"。
- 不包含 skill 列表和简报令牌。Agent 必须真正看过某台机器的简报，才能操作它。
- 不能假设客户端会把 instructions 放进系统提示：规范只说"可以"，实测 Claude Code 2.1.285 把它作为第一条用户消息里的附件注入。所以 instructions 只用于引导，正确性由 §8.4 的令牌机制保证。

服务端为每个 Lane 缓存一个 MCP server 实例，instructions 内容变化时才重建。

### 8.3 工具

工具数量、描述和参数说明严格遵循"最小且必要"原则：只保留无法被现有工具自然吸收的能力（例如 `edit_file` 同时承担局部编辑与整文件写入，`grep` 同时搜索普通路径与 skill 目录），描述只写模型选对工具、填对参数所需的最少内容，避免连接 Lanesh 占用过多 Agent 上下文（由 `internal/mcp/schema_test.go` 中的上下文预算回归测试守护）。

**结果格式**

工具返回纯文本，不返回 JSON（不声明 output schema，也不返回 `structuredContent`）。纯文本比 JSON 省 token，模型也更容易阅读。为了让 Agent 能察觉内容缺失，所有结果都按同样的规则组织（`internal/mcp/render.go`）：

- 第一行以 `[lanesh]` 开头，说明下面是什么。
- 文件内容、命令输出等成段内容以 `[lanesh] begin <名称>` 开始、`[lanesh] end <名称>` 结束。
- Lanesh 自己省略的内容（超出预算、超出上限、二进制文件等）都在原处用一行 `[lanesh] …` 说明省略了多少，以及怎样读取剩下的部分（例如 `read on with offset=8192`）。
- 最后一行总是 `[lanesh] end of result`，错误结果也一样。Agent 没有看到这一行，或者看到 `begin` 却没有对应的 `end`，就说明客户端截断了结果。instructions 中写明了这条规则。

结果有预算，尽量不触发客户端的截断或落盘（兼顾 ~10 KB 内联阈值的 CLI 客户端以及 1 万–2.5 万 token 预算的宿主）：单次默认读取文件与任务输出为 8 KB（显式传 `limit` 可调大），`exec` 默认内联 8,000 字节，`grep` / `get_todo` / `get_project` 默认内联控制在 ~8–8.5 KB 以内，整个结果上限约 7,000 token，`describe_machine` 中的 skill 列表约 2,800 token，列表中的描述最多 140 字符。

所有接受 `machine` 参数的工具，机器离线时都返回明确的错误。

**`list_machines()`**

每台机器一行：名称（本机标记 `(you)`）、系统/架构、默认 shell、在线状态或最后在线时间、skill 数量、是否禁止执行。

**`describe_machine(machine)`**

返回简报令牌（形如 `build-box:k3f9q2ab`，供 `exec` 与 skill 工具使用，见 §8.4）和机器简报：

- 环境：系统、架构、用户、home、默认 shell 和其他可用 shell，以及生效的策略。
- skill 列表：skill 所在目录，以及每个 skill 的名称和描述。这是 Agent 选择 skill 的主要途径：看完列表再用 `read_skill` 读相关的 skill，比关键词匹配更准确。
- 列表超出预算时逐级降级：先只列名称，仍然太长时只给数量，并提示用 `find_skills machine=…` 查看。
- 因同名被覆盖的 skill 单独列出。

**`find_skills(query?, machine?)`**

可选的低成本快速路径，不是最准确的路径。描述中写明：关键词匹配不是语义搜索，一两次查询找不到明确结果时，改用 `describe_machine`，不要反复查询。结果末尾同样提醒这一点。

- 在 Lane 内所有共享 skill 的机器上，按名称和描述匹配；离线机器使用最后一次的快照。
- 同名 skill 合并为一行，列出所在机器，以及各机器上的内容是否一致（`identical` / `versions differ`）。
- 只传 `machine` 时列出这台机器的全部 skill；同时传 `query` 时只在这台机器上搜索。
- 匹配规则：
  - 查询转为小写，按空白和标点（包括连字符）切分成词；连续的汉字切成相邻两字的组合（bigram），单个汉字保留为一个词。
  - 每个词按命中位置计分：与名称完全相同 6 分，等于名称中以 `-`、`_`、`.` 分隔的某一段 4 分，包含在名称中 3 分，包含在描述中 1 分。
  - 覆盖率（命中的词占全部词的比例）优先，其次是得分，最后按名称排序。覆盖率达到 50% 的 skill 都返回；没有时返回最接近的 5 个，并说明它们只是部分匹配。
  - 结果超出预算时，说明还有多少个没有显示，并提示细化查询。不分页。

**`read_skill(machine?, briefing?, skill, path?, paths?, offset?, limit?)`**

- 不传 `path`：返回 skill 目录的绝对路径、`SKILL.md` 内容和文件树。
- `path` 是文件（相对 skill 目录）：读取该文件，默认 8KB，`offset` / `limit` 分段读取；没有读完时写明剩余字节数和下一次的 `offset`。
- `path` 是目录（建议以 `/` 结尾）：列出该目录下的文件树。
- `paths`：一次读取多个文件（最多 20 个），共享 8KB 默认预算；预算用完后没读的文件列在最后，提示下次再读。
- 文件树带文件大小，`SKILL.md` 排在最前，然后是目录、文件。目录按层级逐层展开，直到超出行数预算（随 `SKILL.md` 返回时 60 行，单独列目录时 150 行）；某一层放不下时，先展开文件少的目录，更深的层级不再展开。没有展开的目录显示为一行（文件数和总大小），末尾说明如何用 `path` 列出它。守护进程最多返回 500 个条目，超出时写明。
- 二进制文件只说明大小，不返回内容。
- 只允许访问 skill 目录内的路径，拒绝路径穿越；只依赖 `expose_skills`，不依赖 `allow_exec`。

**`exec(machine?, briefing?, command, cwd?, skill?, shell?, env?, stdin?, timeout_ms?, background?)`**

- `skill`：把工作目录设为该 skill 的目录；与 `cwd` 同时出现时，`cwd` 视为相对 skill 目录的路径。
- `timeout_ms` 默认 30 秒，在 MCP 层上限为 60 秒（低于 Cloudflare 等反向代理约 100 秒的源站超时，避免长命令触发 524 且丢失 `job_id`；超时后任务仍在后台运行）。
- 返回状态行（退出码和耗时，或者"仍在运行"和 `job_id`）、工作目录和 shell，以及 stdout、stderr 两段输出。输出超过 8,000 字节（且省略量不少于 256 字节）时按换行符边界保留头尾，省略处标明已展示的尾部区间以及可直接执行的 `job_read` 参数（含 `job_id`、`offset`、`limit`）。
- 仍在运行时，写明继续读取的 `job_read` 参数（含 `machine`、`job_id`、`offset`、`stderr_offset`、`wait_until` 和 `match`）和终止方法。

**`job_read(machine?, job_id, stream?, offset?, stderr_offset?, limit?, wait_ms?, wait_until?, match?)`**、**`job_kill(machine?, job_id, signal?)`**、**`job_list(machine, all?, include_finished?, limit?)`**

- 分别用于分段读取输出、终止任务、列出任务。Server 缓存近期 `job_id → machine` 路由并在未命中时探测在线机器，因此 `job_read` / `job_kill` 可省略 `machine`；`job_list` 按机器列举仍需 `machine`（stdin 交互写入与自定义静默窗口 `idle_ms` 仅保留在控制协议 `job.write` / `job.read` 与消费侧 CLI 中，不在 MCP 暴露以节省上下文）。
- `job_read` 默认单次读取 8KB（可通过 `limit` 调大），支持 `stream: "both" | "stdout" | "stderr"`（MCP 端对支持 `job.read.wait` 的守护进程默认 `both`，避免遗漏 `stderr`）、负数 `offset` / `stderr_offset` 读流末尾最后 N 字节（通过 `job.read.tail` 特性协商）、`wait_until: "output" | "idle" | "exit"`（`output` 带 300ms 聚包，`idle` 在收到新输出并静默 1.5s 后返回）与 `match` 正则匹配唤醒（仅匹配新输出且覆盖 `wait_until`）；`wait_ms` 上限 60 秒，传 `wait_until` 或 `match` 时默认 30 秒。写明本次读取的字节范围与继续读取的 `offset` / `stderr_offset`，被环形缓冲丢弃的范围也会写明。
- `job_list` 默认只列出当前 access key 正在运行的任务并将多行命令折叠为单行；`include_finished: true` 包含最近保留的已结束任务（默认上限 20，最高 100），`all: true` 列出该 Lane 在这台机器上的全部任务。

**`read_file(machine, path, start_line?, end_line?, offset?, limit?)`**、**`edit_file(machine, path, old_text?, new_text?, edits?, content?, overwrite?)`**、**`list_dir(machine, path?, max_depth?, include_hidden?)`**、**`grep(machine?, briefing?, pattern, path?, skill?, regex?, case_sensitive?, glob?, max_matches?)`**

- 内联文件读取、编辑/写入、目录树与文本检索；普通路径文件操作无需简报令牌，直接传 `machine` 与路径即可。
- `read_file` 默认读 8KB（可通过 `limit` 调大），支持按行号范围读取（输出带行号）或字节分页；PNG/JPEG/WebP/GIF 图片在 4MB 内直接以 MCP 原生 `ImageContent` 返回；其他二进制内容以 base64 返回。
- `edit_file` 支持单次 `old_text` / `new_text` 或 `edits` 批量原子替换并返回 unified diff；传 `content` 时自动创建父目录并原子写入整文件（默认不覆盖，`overwrite: true` 时替换）。
- `grep` 统一搜索普通路径或 skill 目录内的文本文件（默认字面量不区分大小写，`regex: true` 使用 Go RE2 正则，支持逗号分隔的包含与 `!` 排除 `glob` 如 `*.go,!*vendor*`，最多 500 条匹配，跳过二进制、超过 2MB 文件与 `.git` / `node_modules` 等噪音目录）。搜索普通路径时守护进程优先调用 `rg`（自动遵循目标目录内 `.gitignore` 且支持上下文取消），不可用时无缝回退纯 Go 实现；传 `skill` 时限定在 skill 目录内（调用 `skill.grep`，仅需 `expose_skills` 且需简报令牌）；不传 `skill` 时必须指定 `path`（调用 `file.grep`，需要 `allow_exec`，无需简报令牌）。

**`transfer(from_machine, from_path, to_machine, to_path, overwrite?)`**

- 在两台机器之间传输文件或目录，见 §7。返回文件数、字节数和已校验的 `sha256`；无需简报令牌。

**`get_project(project?, offset?)`**、**`update_project(project, ...)`**、**`get_todo(id?, ...)`**、**`update_todo(id?, ...)`**

项目与待办工具，见 §8.5 与 §8.6。

**与旧版本守护进程的兼容**

新版本守护进程方法（如 `file.edit`、`file.list`、`file.grep`）与按 `hello.features` 协商的能力（如 `file.lines`、`job.read.wait`、`job.read.tail`）需要对应版本的守护进程。守护进程会自动升级到 Server 的版本；升级完成之前，调用旧守护进程不支持的能力时，返回"这台机器的 Lanesh 版本较旧，会自动升级，请稍后重试"。

### 8.4 简报令牌（describe gating）

目的：确保 Agent 在操作一台机器之前，已经了解它的环境和已安装的 skill。

**为什么用令牌**

- MCP 2026-07-28 版协议取消了协议层会话和 `Mcp-Session-Id`（SEP-2567、SEP-2575），服务端无法知道两次请求是否来自同一个对话。规范给出的做法是："需要跨调用状态的服务端，使用由服务端签发、作为普通工具参数传递的句柄"。简报令牌就是这样的句柄。
- 不能依赖 instructions 承载简报（见 §8.2 的长度和位置限制）。
- 官方 Skills 扩展（SEP-2640）暂不适用，见 §16。

**令牌**

- 形如 `build-box:k3f9q2ab`。冒号后是对 (Lane, 机器 ID, 机器 skill 索引哈希) 的 HMAC，取 40 位，用 base32 编码为 8 个字符。密钥保存在 Server 的 SQLite 中，Server 不需要保存任何会话状态。
- **短而稳定**：机器的 skill 不变时，令牌不变，多次 describe 得到同一个令牌，不会出现多个令牌互相混淆；skill 一变，令牌随之改变。
- 机器名部分只是方便模型区分，校验时不使用，所以机器改名不会使令牌失效。
- 令牌不是安全凭据（访问控制由 access key 负责），只用于确认 Agent 看过简报，所以 40 位足够。

**校验**

- 仅 `exec`、`read_skill` 与 `grep(skill=…)` 需要简报令牌，且参数在 Schema 中均为可选（省略 `briefing` 时由服务端返回简报而非 JSON Schema 报错；省略 `machine` 时可从 `briefing` 前缀自动推导；校验同时接受完整 `machine:code` 与纯 8 位 `code`）。纯文件操作（`read_file`、`edit_file`、`list_dir`、`grep(path=…)`、`transfer`）与已有任务操作（`job_*`）不要求简报令牌，避免读写项目文件时支付额外的全量 skill 列表上下文开销。
- Server 先用自己缓存的机器状态校验；不匹配时向机器获取一次最新简报再校验，以免因为 Server 的缓存落后而误判。
- **令牌缺失、未知或早于保留历史**时：**不执行任何操作**，直接返回最新完整简报和当前令牌，形式如下。开头一行写明下一步动作：用哪个工具、哪个参数、哪个令牌重试，并说明不需要再调用 `describe_machine`。Agent 阅读后重试一次即可：

  ```
  [lanesh] nothing was run on "build-box": no briefing token was given.
  Next: repeat the same exec call with briefing "build-box:k3f9q2ab". This is the machine's full briefing; no describe_machine needed.
  Machine: build-box (linux/amd64), user dev, home /home/dev
  Shell: zsh (also bash, sh)
  Allows: shared skills yes; commands and files yes
  Skills (3) in /home/dev/.agents/skills (agents):
  - deploy-preview: …
  [lanesh] end of result
  ```

- **持已知历史令牌、仅 skill 发生变动**时（在 `skill_history` 中匹配到令牌对应的旧版本）：
  - 若本次调用显式指向的 skill（`read_skill`、`grep(skill=…)` 或 `exec(skill=…)`）本身被修改、删除或优先级变更：**仍拦截不执行**，但只返回精简的变化 diff 与新令牌，不重传未变化的完整 skill 列表。
  - 若为其他与变动 skill 无关的操作（普通 `exec` 或访问未变动的 skill）：**放行执行**，并在返回结果开头附带新令牌与变化 diff 提示，避免后台无关 skill 更新打断正在进行的工作或并行调用同时倾倒多份完整简报。

**相对于各会话自身认知的变化报告**

不同会话对同一台机器的认知不同：旧会话可能已经读过某个 skill 的旧版本，需要知道具体哪个变了；新会话拿到的就是最新状态，不需要任何"更新"提示。所以变化是相对于**调用方所持令牌**来计算的，而不是按时间：

- Server 为每个 (Lane, 机器) 保存最近 20 个 skill 索引版本（`skill_history`）。每次签发令牌都要先经过一次 describe，并把结果写入历史，所以令牌对应的版本一定在历史里，除非它已经被更新的版本挤出去了。这里记录的是机器的状态历史，与会话无关。
- 收到过时令牌时，Server 在历史版本中逐个校验，找到令牌签发时对应的版本，与当前版本按 skill 名称比较，在简报开头列出：
  ```
  Changes since your last briefing:
  + log-rotate (new)
  ~ deploy-preview (updated; if you read it before, read it again before relying on it)
  - pdf-tools (removed)
  ```
  描述变化或任何文件内容变化都算作 updated，因为每个 skill 都有自己的内容哈希。如果只是同名 skill 的优先级发生变化，会单独说明。
- **没有令牌**（例如新会话）时，返回不带变化标记的普通简报；令牌无法识别，或者早于保留的历史时，只说明令牌未知，不列差异。

**效果**

- Agent 忘记令牌（例如上下文被压缩）时，下一次调用会直接收到简报，恢复只需一次重试，并且恰好在它需要时重新了解了这台机器。
- 子 Agent 没有从主 Agent 拿到令牌时，第一次操作同样会收到简报。
- 与协议版本无关，新旧客户端行为一致。

### 8.5 项目

项目记录某项工作在哪些机器的哪些路径上，以及 Agent 需要知道什么。它是提醒，不是限制：Agent 照样可以在别的路径上工作。用户使用 Agent 时会说明用哪个项目，Agent 再用 `get_project` 读取，所以不需要把会话和项目绑定。

**结构上只保留系统需要依据它做事的东西**，其余都是自由文本，以后想写什么都不用改表结构：

| 类别 | 内容 | 处理方式 |
|---|---|---|
| 系统要依据它做事的 | 名称（在 Lane 内唯一，不区分大小写）；位置：机器和路径 | 字段 |
| 能从机器上实时查到的 | 路径是否存在、符号链接展开后的真实路径（`real_path`）；是否在 Git 仓库里、当前分支、短提交哈希（`commit`）、是否为 linked worktree；目录里有没有 `AGENTS.md`、`CLAUDE.md`、`.claude/CLAUDE.md` | 每次读取时由守护进程检查（`path.inspect`，只读文件，不执行命令），不存储 |
| 意图、规则、约定、进展 | 项目是什么、有哪些规则（例如新需求用 git worktree）、当前状态 | 说明文档：一份自由格式的 Markdown，最多 40KB |

- **位置**是项目主路径的入口。worktree 这类临时工作空间不作为位置登记，需要时写在说明里。
- **进展**不单独记录：说明里简单写一下当前状态即可，源码本身才是最新、最完整的进展。
- **仓库里的 `AGENTS.md` / `CLAUDE.md`** 只提示 Agent 去读，不复制到 Lanesh。`CLAUDE.md` 指向 `AGENTS.md`（软链接）时标出是同一个文件，避免重复读取。机器不允许文件访问（`allow_exec` 为 false）或离线时，不检查，写明原因；成功的 `path.inspect` 结果在服务端短时缓存 10 秒（机器断线立即失效），减少连续读取与 UI 轮询的跨机开销，超时时给出含休眠/系统隐私授权提示的明确说明。
- **修订**：每次修改修订号加一，并保存一份完整快照（名称、说明、位置），保留最近 20 个，可以在界面上查看和恢复。修改都记入审计日志（`project.create` / `project.update` / `project.delete`）。

**工具**

- `get_project(project?, offset?)`：不传项目时列出项目名、未完成待办数和说明的第一段；传项目时返回修订号、各位置及其检查结果、说明正文（超过 ~8KB 时按换行符边界分段并提示 `offset` 续读），以及该项目最多 10 条未完成待办的紧凑摘要。
- `update_project(project, create?, rename?, old_text?, new_text?, edits?, context?, revision?, add_locations?, remove_locations?)`：
  - 修改说明优先用 `old_text` / `new_text` 单处替换或 `edits` 原子批量替换并返回紧凑 unified diff：`old_text` 必须在说明中恰好出现一次，否则失败并提示重新读取，所以不会覆盖别人的修改，也不用把整篇说明发回来。只给 `new_text` 时追加到末尾。
  - `context` 整篇替换说明，必须带上读取时的 `revision`；项目在此之后被改过时失败。
  - `add_locations` / `remove_locations` 增删位置，机器按名称指定。
  - 新建必须写 `create: true`，避免写错名称时误建项目。
- 两个工具都不需要简报令牌：它们只读写 Server 上的数据，检查位置时也不在机器上执行命令。

### 8.6 待办（Todo）

待办用于承接未来要推进的想法、拆解方案与跨会话交接，与 `Project.Context` 形成渐进加载分层：`Project.Context` 保存常驻的项目规则与入口，`Todo` 保存按需展开的离散工作项。待办全部保存在 Server 的 SQLite 中，不依赖任何守护进程在线。

**数据结构**

- **编号**：每条待办拥有内部 ID（`tdo_…`）与 Lane 内单调递增的整数序号（`#1`、`#2`…，删除不复用），口头对话、CLI、MCP 与 Markdown 引用（`#12`）无需额外拼项目名。
- **归属**：可选关联一个 Project（`project_id`）；不指定项目时归入 Lane 收件箱。删除项目时将关联待办解绑到收件箱，不丢失记录。
- **状态机**：`open`（默认待办）、`in_progress`（推进中，记录 `claimed_by` 与 `started_at`）、`blocked`（受阻 / 待人工介入）、`done`（已完成，记录 `completed_at`）、`canceled`（已取消，保留决策记录）。
- **优先级与标签**：`priority` 为 `high` / `normal`（默认）/ `low`；`tags` 为轻量小写标签数组（最多 10 个，无空格）。
- **正文（`body`）与修订历史**：自由格式 Markdown（上限 40 KB），承载目标、方案、文件路径与任务清单（支持 `- [ ]` / `* [ ]` / `+ [ ]` 与有序 `1. [ ]` / `1) [ ]`，服务端自动统计完成进度，Web UI 阅读态支持按源码偏移直接勾选与 `#12` 自动引用跳转）。每次修改递增 `revision` 供乐观锁校验；标题或正文变化时在 `todo_revisions` 保存快照，保留最近 10 个版本，方便审阅与恢复 Agent 的编辑。
- **进展记录（`todo_notes`）**：按时间排列的笔记（单条上限 12 KB），记录交接上下文、阻塞原因与完成结论；在 MCP 与消费侧 API 中只追加、不修改，也不递增 `revision`，不会与正文编辑产生冲突，还可与新建或状态流转在同一次事务中原子提交；管理员可通过 Admin API / Web UI 删除单条笔记。

**工具**

- `get_todo(id?, section?, offset?, project?, status?, tag?, query?, limit?)`：
  - 传 `id`（如 `12`、`#12` 或 `tdo_…`）时按 `section`（默认 `all`，可选 `body`、`notes`、`meta`）返回元信息、正文与进展记录，并将默认输出控制在 ~8.5 KB 内联预算内；超出时按换行符边界分段并给出 `section="body" offset=…` 或 `section="notes" offset=…`（支持负索引读最近 N 条）续读提示，确保任意历史 Note 均可访问。
  - 不传 `id` 时按条件返回紧凑摘要列表（默认 `status: "active"` 即 `in_progress` / `blocked` / `open`，按状态与优先级排序，默认上限 30、最高 100；结果不超过 20 条时附带正文首行摘要）。
- `update_todo(id?, project?, title?, status?, priority?, tags?, old_text?, new_text?, edits?, body?, revision?, note?)`：
  - 省略 `id` 时新建（要求 `title`，`project` 与初始 `note` 均在同一事务中原子提交）；传 `id` 时更新已有待办。
  - 正文编辑与 `update_project` 一致：优先用 `old_text` / `new_text` 或 `edits` 批量原子替换并返回紧凑 unified diff，`body` 整篇替换必须带 `revision`。
  - 支持单次调用同时改状态并追加 `note`；当目标待办已由其他 access key 认领为 `in_progress` 时，在返回结果中显式提示防撞车。
  - MCP 不开放物理删除，清理或作废统一使用 `status: "canceled"`（可附 `note` 说明原因）；物理删除仅限管理员 API / Web UI。
- 两个工具同样不需要简报令牌，修改均记入审计日志（`todo.create` / `todo.update` / `todo.note` / `todo.delete`）。`Instructions` 的项目概览行会在存在未完成待办时附带计数（如 `storefront (3 todos)`）。

## 9. Server

### 9.1 路由

| 路由 | 鉴权 | 说明 |
|---|---|---|
| `GET/POST/DELETE /lanes/{lane}/mcp` | access key | MCP 端点 |
| `/lanes/{lane}/v1/*` | access key | 消费侧 JSON API（供 `lanesh` 客户端命令调用） |
| `POST /lanes/{lane}/join` | join key | 机器加入 |
| `GET /lanes/{lane}/connect` | machine credential | 守护进程 WebSocket |
| `DELETE /lanes/{lane}/membership` | machine credential | 机器主动离开 Lane（`lanesh leave`） |
| `POST /transfers/{id}/upload`、`GET /transfers/{id}/download` | 一次性 ticket | 文件传输数据流 |
| `/api/v1/*` | admin token 或会话 cookie | 管理 API |
| `GET /install.sh`、`GET /install.ps1` | 无 | 安装脚本（从 GitHub Releases 下载与 Server 相同版本的二进制） |
| `GET /healthz` | 无 | 健康检查 |
| `/*` | — | Web UI 静态资源 |

### 9.2 配置

| 环境变量 | 默认值 | 说明 |
|---|---|---|
| `LANESH_LISTEN` | `:8080` | 监听地址 |
| `LANESH_DATA_DIR` | `/data`（镜像）/ `./data`（二进制） | SQLite 和其他数据的目录 |
| `LANESH_PUBLIC_URL` | — | 对外访问地址，用于生成接入片段和安装脚本 |
| `LANESH_ADMIN_TOKEN` | 自动生成 | 管理员凭证 |
| `LANESH_TRANSFER_MAX_BYTES` | 不限 | 单次传输上限 |
| `LANESH_TRANSFER_PART_BYTES` | `16777216`（16 MiB） | 传输上传时单个请求的最大字节数（64 KiB 到 1 GiB），必须小于前置代理的请求体上限；Server 为每个传输最多占用三个分段的内存（两个分段的转发队列和一个正在接收的分段，默认 48 MiB；每个 Lane 最多 8 个并发传输），源机器约两个 |
| `LANESH_TRANSFER_GZIP` | `true` | 两端守护进程都支持时压缩传输流；在快速链路上传输已压缩的数据时可以关闭 |
| `LANESH_AUDIT_RETENTION_DAYS` | `90` | 审计日志保留天数（`0` 表示永久保留） |
| `LANESH_LOG_LEVEL` | `info` | 日志级别：`debug`、`info`、`warn` 或 `error` |

Server 本身只监听 HTTP，TLS 由反向代理（例如 Coolify / Traefik）终止。守护进程拒绝连接非 HTTPS 的 Server，`localhost` 除外。

### 9.3 存储

使用 SQLite（纯 Go 驱动，不依赖 CGO，便于交叉编译）。主要数据表：

- `meta`：实例级键值元数据（自动生成的管理员令牌哈希、简报令牌 HMAC 密钥等）
- `lanes`：`id`、`name`、`created_at`
- `keys`：`id`、`lane_id`、`kind`（`join` / `access`）、`name`、`hash`、`prefix`、`expires_at`、`created_at`、`last_used_at`、`revoked_at`
- `memberships`：`lane_id`、`machine_id`、`display_name`、`credential_hash`、`os`、`arch`、`hostname`、`version`、`expose_skills`、`allow_exec`、`joined_at`、`last_seen`、`revoked_at`
- `skill_snapshots`：`lane_id`、`machine_id`、`index_json`、`updated_at`（用于离线时在 UI 中展示）
- `skill_history`：`lane_id`、`machine_id`、`hash`、`index_json`、`seq`（每台机器内单调递增的序号，不依赖时钟精度）。每个 (Lane, 机器) 保留最近 20 个 skill 索引版本，用于生成变化报告（§8.4）
- `admin_sessions`：Web UI 登录会话
- `projects`：`id`、`lane_id`、`name`、`context`、`locations`（JSON：机器 ID 和路径）、`revision`、`created_at`、`updated_at`、`updated_by`；`project_revisions` 保存每个修订的完整快照，保留最近 20 个（迁移 3）
- `todos`：`id`、`lane_id`、`number`、`project_id`（可空）、`title`、`body`、`status`、`priority`、`tags`（JSON）、`revision`、`claimed_by`、`started_at`、`completed_at`、`created_at`、`created_by`、`updated_at`、`updated_by`；配合 `lane_todo_seq`（Lane 内单调序号）、`todo_revisions`（最近 10 个标题/正文快照）与 `todo_notes`（时间线进展记录，对消费侧只追加、管理员可删除单条）（迁移 4）
- `audit_log`：`id`、`ts`、`lane_id`、`actor`（access/join key ID、machine ID 或 `admin`）、`action`、`machine_id`、`detail`、`result`

数据库迁移内置在二进制中，启动时自动执行，只追加新的迁移，不修改已发布的迁移。迁移 2 为审计日志的分页补齐了索引：按 Lane（以及按机器、动作、发起者筛选）倒序取一页时直接沿索引读取，不对整个 Lane 的记录排序。

**列表分页**：数量会持续累积的列表由 Server 分页，前端按页加载：

- 审计日志：按 ID 游标翻页（`before` 为上一页最后一条的 ID），新记录插入不会造成重复或遗漏。前端每页 50 条，"加载更多"追加下一页，并轮询最新一页。
- 凭证：被吊销和过期的凭证会一直保留，按 `limit` / `offset` 分页，有效的排在前面，再按创建时间倒序；总数在 `X-Total-Count` 响应头中。前端 join key 和 access key 各自分页，每页 20 个。
- 待办：按 `limit` / `offset` 分页（总数在 `X-Total-Count` 响应头中），支持按项目、状态、优先级、标签和关键词筛选；前端每页 20 条分页浏览，页码与筛选条件同步至 URL。
- 机器、Lane 和 skill 列表数量有限，不分页。

### 9.4 审计

- 记录执行的命令、工作目录、退出码、耗时，文件读写与传输的路径和字节数，以及凭证的发放和吊销。
- 不记录命令输出和文件内容。
- 守护进程在本地 `logs/audit.log` 中也记录一份，Server 被攻破时仍可在机器本地追溯。

## 10. Web 管理界面

### 10.1 功能范围（v1）

- 登录：输入 admin token，换取 HttpOnly、Secure、`SameSite=Strict` 的会话 cookie。登录接口有速率限制。
- Lane：列表、创建、重命名、删除。
- 每个 Lane 下：
  - 机器：在线状态、系统、版本、最后在线时间、策略；移除机器（吊销 machine credential）
  - skill：按机器浏览，渲染 `SKILL.md`，查看文件树；标出不同机器上同名 skill 的内容是否一致
  - 凭证：发放（明文只显示一次）、吊销、最后使用时间；分页显示
  - 接入片段：各系统的安装加 join 命令；Claude Code、Codex、Cursor 等客户端的 MCP 配置
  - 项目：列表（含各项目未完成待办数）；详情页分「概览」（实时位置检查、Markdown 说明与 20 条修订历史恢复）与「待办」（该项目专属待办工作区）两个子页签
  - 待办：Lane 级全局工作台（支持按状态分组、跨项目筛选、搜索、快速新建）；详情页支持状态/优先级/归属项目/标签维护、Markdown 方案编辑与冲突处理、阅读态按源码偏移直接勾选任务复选框（含无序与有序列表）与 `#编号` 引用跳转、最近 10 次正文修订对比恢复、时间线进展记录，以及一键复制面向 Agent 的推进/调研指令
  - 活动：审计日志，可按机器、动作和凭证筛选，分页加载
- 实例信息：Server 版本、数据目录、连接数。

只做查看和管理，不提供 Web 终端或在界面中执行命令。

### 10.2 技术

- SvelteKit + `adapter-static`（SPA）+ TypeScript，Svelte 5。
- 样式使用 CSS 变量定义设计令牌，不引入重型组件库。
- 代码检查与格式化使用 Vite/VoidZero 生态的 `oxlint` 和 `oxfmt`；Svelte 编译器诊断和类型检查由 `svelte-check` 负责。
- 国际化：英文为默认，同时提供简体中文。
- 开发时使用 Vite 开发服务器，把 `/api`、`/lanes` 代理到本地 Go Server。
- 项目中的 Svelte 相关 skill 放在 `.agents/skills/`，`.claude/skills/` 下创建指向它们的符号链接。

### 10.3 嵌入方式

- 前端构建输出到 `web/build/app/`，`web/embed.go` 用 `//go:embed all:build` 把它编进二进制，单二进制即可提供完整服务。
- `go:embed` 不能引用上级目录，所以嵌入代码必须放在 `web/` 包内，由 Server 引用。
- 仓库中保留 `web/build/.gitkeep`，确保未构建前端时（例如 `go install`）也能编译；此时 UI 显示“界面未构建”的提示页。构建工具只清理 `web/build/app/`，不会删掉这个占位文件。
- 代价只是二进制体积增加几 MB，以及修改前端后需要重新编译 Go 程序，这两点都可以接受。

### 10.4 视觉与品质标准

- 风格：简约、扁平，以排版、留白和细节取胜，定位为精致的工具型产品，不做大按钮、大海报式的营销页风格。
- 品质目标：达到 Awwwards、Webby Awards、FWA 获奖作品的水准。
- 自查清单：字体层级与节奏、栅格与间距一致性、克制的用色与对比度、细微的过渡与反馈动效、空状态 / 加载 / 错误状态、深色模式、键盘可访问性与焦点样式、响应式布局。
- 流程：每完成一轮，在浏览器中截图，逐条对照清单自查和改进，直到达到标准。

## 11. 安装、服务管理与升级

### 11.1 安装途径

| 途径 | 命令 |
|---|---|
| npm | `npm i -g lanesh` 或 `npx lanesh ...` |
| 安装脚本（Unix） | `curl -fsSL https://<server>/install.sh \| sh` |
| 安装脚本（Windows） | `irm https://<server>/install.ps1 \| iex` |
| 手动 | 从 GitHub Releases 下载对应平台的压缩包或独立二进制 |

所有途径最终都把受管二进制放到 `~/.lanesh/bin/`。为了让 `lanesh` 可直接全局执行，安装脚本和 `lanesh join`（以及 `lanesh update`）在默认 `LANESH_HOME` 且未设置 `LANESH_NO_MODIFY_PATH=1` 时会自动配置 `PATH`：

- **macOS / Linux**：若 `~/.lanesh/bin` 尚不在 `PATH` 中，且当前 `PATH` 中没有指向受管二进制或全局 npm 启动器的 `lanesh`（忽略 `npx` / `dlx` / `bunx` 等临时 `node_modules/.bin` 入口），按 `~/.local/bin` → `~/bin` → `/usr/local/bin` 顺序寻找第一个已在当前 `PATH` 中、当前用户无需 `sudo` 可写且非 Homebrew 的目录创建指向 `~/.lanesh/bin/lanesh` 的软链接（不覆盖非 Lanesh 文件）；若没有匹配目录，则幂等地向当前 shell 配置文件（`.zshrc` / `.bashrc` / `.bash_profile` / `config.fish` / `.profile`）追加 `~/.lanesh/bin` 并提示重载或新开终端。
- **Windows**：将 `%USERPROFILE%\.lanesh\bin` 写入当前用户的 `Path` 环境变量（保留原有类型并广播 `WM_SETTINGCHANGE`），不依赖需要管理员权限的符号链接。

### 11.2 npm 包

- 只发布一个包 `lanesh`，内容是一个很小的 JS 启动器，不包含二进制，也不使用 postinstall。
- 运行时：如果受管二进制不存在，或版本低于 npm 包的版本，就从 GitHub Releases 下载与 npm 包版本相同的独立二进制（`lanesh_<version>_<os>_<arch>[.exe]`，无需解压），校验 `checksums.txt` 中的 sha256 后放入 `~/.lanesh/bin/`；如果受管二进制版本更高（已经自动升级过），直接使用它。然后把参数原样转交给它执行。
- 这样可以兼容 `--ignore-scripts` 和 `npx`，并且二进制的升级不会与 npm 的文件管理冲突。

### 11.3 后台服务

`lanesh join` 会把守护进程安装为当前用户级别的后台服务：

| 系统 | 机制 | 说明 |
|---|---|---|
| macOS | launchd LaunchAgent（`~/Library/LaunchAgents`） | 登录后自动启动，崩溃后自动重启 |
| Linux | `systemd --user` | 无桌面的服务器需要执行一次 `loginctl enable-linger <user>`（需要 sudo），否则用户退出登录后服务会停止；`lanesh doctor` 会检测并提示 |
| Windows | 用户登录时触发的计划任务（Task Scheduler） | 不使用 Windows Service：Service 默认以 SYSTEM 运行，home 目录和环境都不对 |

必须以当前用户身份运行，否则无法读取该用户的 skill 目录，也拿不到用户的环境。

服务启动的命令是 `~/.lanesh/bin/lanesh daemon`，`LANESH_HOME` 通过服务配置传入。macOS 用 launchd 的 `KeepAlive`，Linux 用 systemd 的 `Restart=always`，进程退出后都会被自动重新拉起。

Windows 有两处特殊处理：

- **不弹控制台窗口**：用户登录时运行控制台程序会出现一个黑窗口，所以计划任务通过 `conhost.exe --headless` 启动 lanesh。
- **退出后重新拉起**：计划任务的"失败时重新启动"只在任务启动失败时生效，不会在进程退出后重启。所以计划任务运行的是 `lanesh daemon --supervise`，它作为守护父进程启动真正的 `lanesh daemon`，子进程退出后按退避策略重新拉起。子进程放在带 `KILL_ON_JOB_CLOSE` 的 Job Object 中，父进程结束时子进程会一起结束。`lanesh stop` 会结束计划任务，并终止记录在 `supervisor.pid` 中的父进程。

守护进程用锁文件 `~/.lanesh/daemon.lock` 保证同一时间只运行一个实例，并把连接状态写入 `~/.lanesh/state.json`，供 `lanesh status` 和 `lanesh doctor` 读取。

守护进程每隔几秒重新读取一次配置文件。`lanesh join`、`lanesh leave`、`lanesh config set` 修改配置后无需重启服务：新增的 Lane 会自动连接，移除的 Lane 会自动断开，策略或机器名变化会触发重新连接。

### 11.4 自动升级

- 守护进程在每次握手（`welcome`）时获得 Server 版本。Server 升级重启后，所有守护进程都会重连，从而拿到新版本号。
- 目标版本 = 所有已连接 Server 中最高的发布版本（`internal/update/update.go` 的 `IsRelease`：接受正式版与 `-rc.*` 候选发布版，排除开发版及其他预发布版）。只升级，不自动降级。
- 目标版本高于当前版本时：
  1. 从 `https://github.com/jtsang4/lanesh/releases/download/v<version>/` 下载对应平台的独立二进制 `lanesh_<version>_<os>_<arch>[.exe]` 和 `checksums.txt`（直接下载链接，不走 GitHub API，没有限流问题）
  2. 校验 sha256
  3. 原子替换 `~/.lanesh/bin/lanesh`。Windows 上不能覆盖正在运行的 exe，所以先把当前文件改名为 `.old`，再放入新文件，下次启动时删除 `.old`
  4. 以退出码 75 退出进程，由服务管理器（Windows 上是守护父进程）重新拉起
- 只有当守护进程运行的就是受管二进制（`~/.lanesh/bin/lanesh`）时才会自动升级；从开发目录直接运行的守护进程不会替换自己。
- 升级来源可以通过 `[update] source` 配置（便于 fork 或镜像），也可以用 `[update] auto = false` 关闭自动升级。
- `lanesh update` 手动触发，`lanesh update --version <v>` 安装指定版本（允许降级）。
- 镜像中不需要包含客户端二进制。

### 11.5 CLI

| 命令 | 说明 |
|---|---|
| `lanesh connect <lane-url> [--key] [--machine]` / `disconnect` | 保存或清除消费侧 Lane URL 与 access key（写入 `~/.lanesh/client.toml`，支持 `/lanes/<id>` 或 `/lanes/<id>/mcp`） |
| `lanesh machines` / `describe <m>` / `skills [query]` / `skills read\|grep` | 消费侧查看机器、环境与 skill（均支持 `--json`） |
| `lanesh exec <m> [flags] -- <cmd...>` | 在远端执行命令并按 ≤30s 分片透明轮询输出（兼容 Cloudflare 等反向代理超时）；支持 `--bg`、`--timeout`、`--cwd`、`--skill`、`--env`、`--stdin` |
| `lanesh jobs <m>` / `jobs read\|write\|kill` | 列出、读取/跟踪（`-f` / `--wait` / `--until` / `--match`）、写入或终止后台任务 |
| `lanesh read` / `write` / `edit` / `ls` / `grep` | 读写、局部替换、列目录与搜索远端文件（`<machine>:<path>`） |
| `lanesh cp <src> <dst> [--overwrite]` | 跨机器或本机与远端互拷（本机已加入同一 Lane 时自动走流式 `/transfer`，否则对 ≤1 MiB 单文件自动回退内联读写） |
| `lanesh project list` / `get <p>` / `update <p>` | 读写共享项目及其位置实时探侦结果 |
| `lanesh todo list` / `add` / `show` / `update` / `start\|block\|done\|cancel\|reopen` / `note` | 管理共享待办、状态流转与进展记录 |
| `lanesh server` | 运行 Server |
| `lanesh join <lane-url> --key <join-key> [--name] [--no-exec] [--no-service]` | 加入 Lane，把当前二进制复制到受管目录，安装并启动后台服务 |
| `lanesh leave <lane> [--keep-service]` | 离开 Lane 并通知 Server；没有剩余 Lane 时卸载服务 |
| `lanesh status [--json]` | 服务状态、已加入的 Lane、各连接状态、版本 |
| `lanesh logs [-f]` | 查看守护进程日志 |
| `lanesh start` / `stop` / `restart` | 控制后台服务 |
| `lanesh update [--version] [--check]` | 手动升级到 Server 的版本（或最新发布版本） |
| `lanesh doctor [--refresh-env]` | 诊断 PATH、服务、linger、连通性、版本，刷新执行环境 |
| `lanesh config show` / `set <key> <value>` / `unset <key>` | 查看和修改本地配置与策略 |
| `lanesh admin login <server>` / `logout` | 保存或删除管理员凭证，供下列命令使用 |
| `lanesh lane list` / `create` / `rename` / `delete` | Lane 管理（调用管理 API） |
| `lanesh key list` / `create` / `revoke` | 凭证管理 |
| `lanesh machine list` / `remove` | 查看或移除 Lane 中的机器 |
| `lanesh daemon [--supervise]` | 守护进程本体，由后台服务调用 |
| `lanesh healthcheck` | 请求本地 `/healthz`，供容器健康检查使用 |
| `lanesh version [--short]` | 输出版本、提交哈希与构建时间 |

所有命令均支持全局参数 `--home <dir>`（默认 `$LANESH_HOME` 或 `~/.lanesh`）。

## 12. 部署

### 12.1 容器镜像

- 发布到 `ghcr.io/jtsang4/lanesh`，标签为 `<version>`、`<major>.<minor>` 和 `latest`，支持 `linux/amd64` 和 `linux/arm64`。
- 基础镜像使用 distroless static（非 root，UID 65532），镜像中只有一个二进制。`/data` 由 `WORKDIR` 创建并归属该用户，新建的命名卷可以直接写入；如果改用宿主机目录挂载，需要先把目录属主设为 65532。
- 健康检查通过 `HEALTHCHECK CMD ["lanesh", "healthcheck"]` 实现，不依赖镜像中的 curl 或 wget。
- 数据目录 `/data` 需要挂载持久卷。

```yaml
# deployments/docker-compose.yml
services:
  lanesh:
    image: ghcr.io/jtsang4/lanesh:latest
    command: ["server"]
    restart: unless-stopped
    environment:
      LANESH_PUBLIC_URL: https://lanesh.example.com
      LANESH_ADMIN_TOKEN: ${LANESH_ADMIN_TOKEN:-}
    volumes:
      - lanesh-data:/data
    ports:
      - "8080:8080"
volumes:
  lanesh-data:
```

在 Coolify 中部署时，配置域名、环境变量和 `/data` 持久卷即可；反向代理需要允许 WebSocket 升级（Coolify 默认支持）。

### 12.2 单二进制

```bash
LANESH_PUBLIC_URL=https://lanesh.example.com lanesh server
```

前端已嵌入二进制，只需要准备好数据目录和反向代理。

## 13. 构建与发布

- **触发**：推送 `v*` 标签。
- **前端**：先构建 `web/`，产物进入 `web/build/app/`，供 `go:embed` 使用。
- **GoReleaser**：
  - 构建 `darwin`、`linux`、`windows` × `amd64`、`arm64`，`CGO_ENABLED=0`
  - 产出压缩包（Windows 为 zip）、独立二进制（供 npm 启动器、安装脚本和自动升级使用）和 `checksums.txt`，先以 Draft Release 上传到 GitHub Releases
  - 构建多架构镜像，推送到 GHCR
- **macOS 签名与公证**：独立 `sign-macos` job（`macos-15`）下载 `darwin` 二进制，通过 `scripts/sign-macos.sh` 使用 `Developer ID Application` 签名（固定标识 `com.skemind.lanesh`，使 macOS TCC 权限跨自动升级保持有效）并提交 Apple 公证，重打包 `darwin_*.tar.gz`、刷新 `checksums.txt` 后转为正式 Release。
- **npm**：独立 job（等待签名发布完成），把启动器包的版本设为标签版本后，通过 npm trusted publishing（GitHub Actions OIDC，无需长期 token）发布，并自动生成 provenance。预发布版本（标签含 `-`）发布到 `next` dist-tag。具体步骤见 `docs/releasing.md`。
- **版本注入**：通过 `-ldflags` 注入版本号、提交哈希和构建时间。
- **CI**：仅文档改动时跳过；其他推送和 PR 按路径变更触发对应 job，涵盖三平台 Go 测试（`go mod tidy -diff`、`go vet`、`go test`）、三平台后台服务生命周期测试（`scripts/service-test.sh`）、三平台安装脚本测试（`scripts/install-test.sh`）、golangci-lint 与 actionlint、前端 lint / 类型检查 / 单元测试 / 构建、npm 启动器测试、GoReleaser 配置检查，以及快照镜像构建与容器冒烟测试。

## 14. 项目结构

参考 golang-standards/project-layout：

```
cmd/lanesh/                # 唯一入口，按子命令分发
internal/
  cli/                     # 子命令定义
  server/                  # HTTP 路由、Lane 与连接管理、管理 API
  mcp/                     # MCP 工具实现与简报令牌检查
  daemon/                  # 守护进程：连接、请求分发
  skills/                  # skill 扫描、去重、监听、哈希
  runner/                  # 任务管理、环形输出缓冲、shell 选择、进程树控制
  files/                   # 文件读写与传输
  protocol/                # 控制协议消息类型与版本
  store/                   # SQLite 访问与迁移
  auth/                    # 凭证生成、哈希、校验
  service/                 # launchd / systemd --user / Windows 计划任务
  update/                  # 自动升级
  version/                 # 构建信息
internal/server/scripts/   # install.sh、install.ps1 模板（由 Server 渲染）
web/                       # SvelteKit 前端与 embed.go
build/
  package/Dockerfile
  npm/                     # npm 启动器包
deployments/               # docker-compose 示例
scripts/                   # dev.sh（本地演示环境）、service-test.sh（服务生命周期测试）、install-test.sh（安装脚本测试）、sign-macos.sh（macOS 签名与公证）
docs/                      # 设计、管理 API、发布流程
.agents/skills/            # 项目级 skill
.claude/skills/            # 指向 .agents/skills 的符号链接
```

主要依赖：MCP 官方 Go SDK（`github.com/modelcontextprotocol/go-sdk`）、`github.com/coder/websocket`、纯 Go 的 SQLite 驱动（`modernc.org/sqlite`）、`github.com/pelletier/go-toml/v2`、`go.yaml.in/yaml/v4`、`github.com/fsnotify/fsnotify`、`github.com/spf13/cobra`、`golang.org/x/sys`、`golang.org/x/term`。

端到端测试位于 `internal/server/e2e_test.go`：在进程内启动 Server 和多个守护进程，用官方 MCP SDK 客户端走完整链路。

## 15. 安全

### 15.1 威胁模型

- **access key 等同于对 Lane 内所有开放执行的机器的完全控制权**，需要按最高敏感级别保管。泄露后应立即在 Web UI 中吊销。
- **Lane 是信任边界**：Lane 中的 skill 内容会被 Agent 当作指令执行。任意一台提供方机器被攻破，都可以对消费该 Lane 的 Agent 实施提示注入。只把互相完全信任的机器放进同一个 Lane。
- **Server 能看到所有流量的明文**（命令、输出、文件），所以必须自托管在可信环境中。端到端加密不在 v1 范围内。

### 15.2 措施

- 强制 HTTPS（`localhost` 除外），凭证仅存哈希，常量时间比较。
- 各类凭证可单独吊销；machine credential 吊销后立即断开连接。
- 提供方策略在机器本地生效，Server 和消费方都无法越权。
- 守护进程以普通用户身份运行，不提权。
- `read_skill` 拒绝访问 skill 目录以外的路径。
- 登录和加入都有速率限制。只有当请求来自本机或内网地址（即前置反向代理）时，才信任 `X-Forwarded-For` / `X-Real-IP`。
- 每台机器同时最多运行 64 个任务；`job_kill` 和守护进程退出都有超时，脱离进程组的子进程不会让任务永远处于运行状态。
- 某个 Lane 被移除或关闭执行权限时，守护进程会结束该 Lane 正在运行的任务。
- Server 和机器本地双重审计。
- 自动升级只从配置的来源下载，并校验 sha256。

## 16. 路线图

### 已实现能力

- **核心链路**：Server（Lane、凭证、加入、WebSocket 控制通道）+ 守护进程（握手、心跳、重连）+ SQLite 持久化与迁移
- **MCP 与 skill 体系**：`list_machines`、`describe_machine`、`find_skills`、`read_skill`、`grep`，非阻塞简报更新通知与精简 diff 拦截，结果与工具 Schema 上下文预算，SSE 心跳保活
- **执行、文件与消费侧 CLI**：`exec` 与支持双流/条件等待/正则唤醒的 `job_read`、`read_file`（行范围 + 原生图片返回）、`edit_file`（局部替换 diff + 整文件写入）、`list_dir`、`grep`、支持分段上传/gzip/sha256 的 `transfer`，以及无状态消费侧 JSON API 与 `lanesh connect / exec / cp / read / write / edit / ls / grep / jobs / project` 客户端命令，macOS / Linux / Windows 三平台适配
- **项目与待办上下文**：`get_project` / `update_project`（位置实时探侦、Markdown 上下文与 20 条修订历史）、`get_todo` / `update_todo`（按 Lane 递增编号、状态机与认领防撞车、10 条正文修订快照、消费侧只追加且管理员可删除单条的进展笔记、Web UI 交互式复选框与一键复制 Agent 指令、`lanesh todo` CLI）
- **运维与分发**：后台服务管理、`doctor`、自动升级、npm 启动器、安装脚本、GoReleaser 与 GHCR 镜像、嵌入式 SvelteKit 管理界面

### 后续规划

- **官方 Skills 扩展（SEP-2640，`io.modelcontextprotocol/skills`）**：在主流宿主支持后评估接入。截至 2026 年 11 月，Claude Code、Codex、Cursor、VS Code 都还不支持，只有调试器和少数客户端部分支持。另外，该扩展默认 skill 在宿主本机使用和执行，没有表达"必须在某台远程机器上执行"的方式；接入时需要设计好执行位置的表达，避免宿主把脚本拿到 Agent 本机执行。
- PTY 与交互式终端（Unix pty / Windows ConPTY）
- 远程 MCP connector 所需的 OAuth
- 把 skill 以 MCP resources / prompts 的形式暴露
- 端到端加密、点对点直连传输
- 更细粒度的策略（命令白名单、路径白名单）

## 17. 已知限制

- Server 只支持单实例运行。
- 只消费、未运行守护进程的机器不能作为文件传输的目标。
- 守护进程重启会终止所有正在运行的任务。
- 只有正式发布版和 `-rc.*` 候选发布版才会触发客户端自动升级；Server 运行开发版本或其他预发布版本时，客户端不会自动升级。
