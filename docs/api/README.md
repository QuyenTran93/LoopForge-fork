# LoopForge HTTP API

本文档以 `internal/httpapi/server.go`、`dispatch.go`、`schedule.go` 的当前实现为准。接口按领域拆分：

- [协作与需求](collaboration.md)：项目、仓库、Issue、评论、澄清和任务
- [能力注册表](registry.md)：Agent、规则、Skill、MCP、执行器、环境与沙箱配置
- [资产进化](evolution.md)：问题诊断、候选回放、项目内灰度、版本与回滚
- [编排与运行](orchestration.md)：LOOP、运行、审批、日志、制品、分析和定时任务
- [共享 AI 定时任务与订阅](shared-schedules.md)：发布版本、业务参数、独立执行与手动升级
- [外部同步](sync.md)：工蜂/TAPD 同步

## 基础约定

- 基础 URL 示例：`http://127.0.0.1:8090`。
- 除下载和 SSE 外，请求与响应均为 UTF-8 JSON。写请求使用 `Content-Type: application/json`。
- JSON 请求体上限为 2 MiB。
- 时间使用 RFC 3339，例如 `2026-09-02T12:00:00Z`。
- 服务可能对普通响应启用 gzip；客户端可发送 `Accept-Encoding: gzip`。SSE、OTLP 和显式请求 `text/event-stream` 的响应不压缩。
- 列表接口除运行日志/遥测外均为完整数组，没有通用分页。
- 浏览器跨域仅允许与 API 相同的 host；异源请求返回 `403`。预检 `OPTIONS` 返回 `204`。

### 认证

生产环境设置 `AGENTFLOW_AUTH_REQUIRED=true` 后：

- Studio 使用 `/login.html` 密码登录后签发的 HttpOnly Cookie；`POST /api/auth/password` 需要同源 Origin 和 JSON `{login,password}`。
- 登录用户在「接入方式 → 我的 Token」申请个人 Token；REST API 与 MCP 使用
  `Authorization: Bearer afp_<token>`。
- Token 明文只展示一次，支持有效期、最近使用时间和即时撤销。
- `GET/POST /api/auth/tokens`、`DELETE /api/auth/tokens/{id}` 只接受登录 Cookie，
  不允许 Bearer Token 自行创建更多 Token。
- 缺失、过期或已撤销的凭据返回 `401`，并带
  `WWW-Authenticate: Bearer realm="AgentFlow"`。
- `-basic-user` / `-basic-pass` 是兼容旧部署的外围 Basic Auth。
- 文档示例统一使用环境变量，避免把凭据写入历史：

```bash
export AGENTFLOW_URL=http://127.0.0.1:8090
export AGENTFLOW_TOKEN='afp_xxx'
curl -H "Authorization: Bearer $AGENTFLOW_TOKEN" "$AGENTFLOW_URL/api/health"
```

### 通用响应和状态码

错误通常为：

```json
{"error":"错误说明"}
```

- `200 OK`：读取、更新、动作成功；部分写接口返回 `{"ok":true}`。
- `201 Created`：创建运行、派发任务或克隆 LOOP 成功。
- `204 No Content`：删除 LOOP 或 CORS 预检成功。
- `400 Bad Request`：JSON 无效、字段缺失、引用无效或业务参数错误。
- `401 Unauthorized`：Basic Auth 失败。
- `403 Forbidden`：异源请求被拒绝或当前实例禁用执行。
- `404 Not Found`：资源或子路径不存在。
- `405 Method Not Allowed`：路径存在但方法不支持。
- `409 Conflict`：版本冲突、状态不允许、重复派发、运行中资源阻止删除或调度器关闭。
- `500 Internal Server Error`：流式输出不受支持或澄清执行器失败。
- `504 Gateway Timeout`：AI 澄清超过 10 分钟。

注意：底层存储/引擎的大多数错误当前映射为 `400`，不是 `500`。部分 `PUT` 注册接口要求 `id`，缺失时当前实现可能返回空的 `200`；调用方仍应将 `id` 视为必填。

### 显示语言

服务端按显示语言返回面向用户的文案（错误 `error` 字段、提示、通知等），支持 `zh`、`en`、`vi`。优先级从高到低：

1. 请求头 `X-LoopForge-Language: zh|en|vi`（API 调用推荐显式传）。
2. Cookie `loopforge_lang=zh|en|vi`（Web 界面按当前界面语言写入）。
3. `Accept-Language` 中第一个明确的语言：`zh*` → `zh`，`vi*` → `vi`，其它 → `en`；`*` 与 `und` 跳过。
4. 都没有时使用部署默认语言 `LOOPFORGE_DEFAULT_LANGUAGE`（未设置时为 `zh`）。

`/api/` 响应带 `Content-Language: zh-CN|en|vi`，并带 `Vary: Accept-Language, Cookie, X-LoopForge-Language`。

- `zh`：返回源文案原文。
- `en`：JSON 错误的 `error` 字段按英文目录翻译（精确匹配 → `%s/%d/%v/%q` 模式匹配 → 已知格式 → 按状态码的通用句）。
- `vi`：只是显示语言。文案先查越南语目录，缺失时回退英文，不会返回中文源文案；保存的内容语言（运行、定时任务、助手任务、需求分析、Bot 会话）和发给 AI 的提示词使用 `en`。

只改写错误响应的 `error` 字段；错误码等其它字段、成功响应、流式事件、文件和代理响应保持原样。

## API 索引

### 通用

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/api/health` | 健康检查，返回 `{"status":"ok","role":"api"}` |
| `GET` | `/api/capabilities` | 列出公共 HTTP/MCP 操作清单 |
| `GET` | `/api/bootstrap` | 一次获取 Studio 初始化目录和存储信息 |
| `POST`, `DELETE` | `/mcp` | 无状态 MCP Streamable HTTP 入口 |

### 协作与需求

| 方法 | 路径 |
|---|---|
| `GET`, `POST`, `PUT` | `/api/projects` |
| `GET` | `/api/projects/{id}` |
| `GET`, `POST`, `PUT`, `DELETE` | `/api/repositories` |
| `GET` | `/api/repositories/{id}` |
| `GET`, `POST`, `PUT` | `/api/issues` |
| `GET` | `/api/issues/{issueId}` |
| `POST` | `/api/issues/{issueId}/comments` |
| `GET` | `/api/issues/{issueId}/runs` |
| `POST` | `/api/issues/{issueId}/chat-clarify` |
| `POST` | `/api/issues/{issueId}/reopen` |
| `POST` | `/api/issues/{issueId}/dispatch` |
| `POST` | `/api/chat-clarify` |
| `POST` | `/api/chat-clarify/cancel` |
| `GET` | `/api/tasks` |
| `GET` | `/api/tasks/{id}` |

#### Epic 分支（`AGENTFLOW_EPIC_BRANCHES`）

开启 `AGENTFLOW_EPIC_BRANCHES`（默认关闭）后，有子需求的父需求即为 epic，流程详见 [Issue dependencies → Epic branches](../issue-dependencies.md#epic-branches)：

- **命名与创建**：分支名为 `feature/epic-<父需求编号>`（仓库工作分支命名为 `prefix` 模式时为 `<prefix>epic-<编号>`）。保存有子需求的需求、或保存父需求尚无 epic 分支的子需求时，平台以保存者的凭据从仓库默认分支创建该分支，并记录到父需求的 `repositoryBranches`（单仓库时同时写入 `baseBranch`）。已记录的分支不会被重新创建。
- **`warnings`**：`POST/PUT /api/issues` 的响应可能附带 `warnings: string[]`（新增字段，旧客户端可忽略）：远端不可达或缺少凭据时保存仍返回 `200`，该仓库不记录分支；编辑把已记录的 epic 分支留空时，分支被保留并给出提示。
- **子需求派发**（`POST /api/issues/{issueId}/dispatch`、定时任务）：base branch 与 MR 目标分支均为父需求的 epic 分支，不使用仓库的定时集成分支，LOOP 结束后平台也不做合并；子需求自己的 LOOP 负责 MR 工作分支 → epic 分支的评审与合并，`mode=mr` 门禁与 verify-merged 只认可合入 epic 分支的 MR。
  - 父需求缺少子需求某个仓库的 epic 分支时返回 `409`：`Parent issue #N has no epic branch for repository X; save the parent issue with repositories bound first`。
  - 父需求已完成或取消（`done`/`closed`/`cancelled`）、已在外部跟踪系统关闭（即使本地状态尚未同步）或其 epic MR 已合并时返回 `409`：`Parent issue #N is done; its epic branch no longer receives child merge requests …`；父需求记录的分支是默认分支、`master` 或集成分支时返回 `409`：`Parent issue #N uses the shared branch … as its epic branch …`。定时任务跳过这类被拒绝的子需求，继续派发其他需求，并把被跳过的子需求列为 `dependency` 阻塞项（`reason` 与父需求的 `stuck` 条目记录拒绝原因）；定时基线守卫不会因子需求对齐或阻塞仓库。
  - 子需求自身的工作分支（手动或延期重跑）等于 epic 分支时返回 `400`。
- **父需求派发**：所有子需求完成（`done`/`closed`）后，父需求在已有 epic 分支上继续，MR 目标为仓库默认分支；由父需求自己的 LOOP 合并 epic → 默认分支，平台不会自动合并。
- **嵌套 epic（中间 epic）**：既是子需求又有子需求的需求，其 epic 分支从父需求的 epic 分支（而非默认分支）创建，派发时在自己的 epic 分支上继续，base branch 与 MR 目标均为父需求的 epic 分支。父需求缺少该仓库的 epic 分支、已完成或使用共享分支时，保存仍返回 `200`，该仓库的中间 epic 分支被跳过并在 `warnings` 中说明原因，绝不从默认分支创建；来源分支在远端不存在时 `warnings` 会明确指出。
  - 修改 epic 的父需求（或将其脱离父需求），且它仍保留已记录的 epic 分支（有子需求时为任意分支，子需求已脱离时为以其自身 epic 分支命名的分支；已结束的 epic 同样适用），而该分支切自一个仍存在、工作尚未进入默认分支的父需求的 epic 分支时，`PUT`/`POST /api/issues` 返回 `409`：`Issue #N already records the epic branch … cut from the epic branch of parent issue #M …`。请按需把该分支合并到父需求的 epic 分支，并在远端删除它，再以 `clearEpicBranches: true`（可省略分支字段，平台会从新的基准重新创建 epic 分支；被清除的旧分支仍在远端或无法检查远端时，移动返回 `409`：`Issue #N cannot clear the epic branch …`；其下仍记录切自旧 epic 分支的嵌套 epic 会在 `warnings` 中列出）或指定其他分支保存。顶层 epic、保留的分支由平台从默认分支创建的 epic（见 `epicBranchSources`，例如把移到某 epic 下的顶层 epic 移回）、父需求已交付（标记为已交付且交付 MR 确实已合并；MR 标明仓库或 epic 绑定多个仓库时，每个仓库各需一个标明该仓库的已合并 MR，未标明仓库的 MR 只对绑定单个仓库的 epic 有效；所有祖先亦然）的 epic 可直接移动；嵌套 epic 也可移到已包含其父需求已合并工作的祖先 epic 下（嵌套 epic 合入其父 epic 分支的交付 MR 记为已集成并计入）。仅完成、关闭，或交付 MR 仍打开、缺失（顶层 epic 仅集成亦然）的父需求不算已交付。因父需求已交付而允许的脱离或直接移到其他 epic 下，会把保留的分支记录为切自默认分支，便于之后再移动；移到仅包含父需求工作的祖先下则保留原来源记录。来源按仓库重置：父需求工作只在部分仓库进入默认分支时，仅这些仓库保留的分支被记为切自默认分支，其余仓库仍受保护。移动清除或替换 epic 分支时，其下嵌套 epic 中指向旧分支的来源记录会改为“已重新切出的父 epic 分支”（`epicBranchSources` 中的固定标记，不是分支名），因此这些嵌套 epic 远端已存在的旧分支既不会被当作切自新分支，也不会在脱离后被当作切自默认分支记录。父需求已删除时，没有来源记录的保留分支在脱离后被记为切自“已删除的前父需求的 epic 分支”（`epicBranchSources` 中的固定标记，不是分支名，仍按切自其他 epic 分支处理）。移动替换或清除 epic 分支时，其下仍记录切自旧 epic 分支的嵌套 epic 会在 `warnings` 中列出。远端已存在的中间 epic 分支只有在平台曾为该需求从同一父 epic 分支创建时才会被记录，否则在 `warnings` 中说明且不记录。父需求已被删除时清空父需求会成功保存并给出警告，移到其他 epic 下则返回 `409`。因保留 epic 分支而拒绝移动的 `409` 带有 `code: "epic_branch_reparent"`，Web 需求表单会据此询问是否以 `clearEpicBranches: true` 重新保存。保存期间若另一次保存改动了该需求的父需求、分支或 epic 分支来源，写入时返回 `409`：`Issue #N was changed by another save meanwhile …`，请重新加载后再保存。中间 epic 没有记录自己的 epic 分支时，启动 LOOP 返回 `409`：`Nested epic issue #N records no epic branch of its own for repository …`（定时 LOOP 会跳过它），保存该需求创建 epic 分支后再启动。
  - 父需求已被删除、但仍保留已记录 epic 分支的有子需求的需求，派发时返回 `409`：`The parent issue of #N no longer exists …`，需先将其保存为无父需求。父需求已结束的中间 epic 派发返回 `409`，建议与上述规则一致：父需求已交付（其交付 MR 及所有祖先的交付 MR 均已合并；MR 标明仓库或 epic 绑定多个仓库时每个仓库各需一个）时可直接脱离或移动，否则先按需合并并删除其 epic 分支。
  - 延期期间新增了子需求的需求（成为中间或顶层 epic）重跑时继续使用已记录的 epic 分支（其中包含子需求已合并的工作），而非延期运行推送的工作分支；两者不同时返回 `409`：`Issue #N has children now and records the epic branch … but its deferred LOOP pushed the work branch …`，定时任务跳过该需求。请按需把延期的工作分支合并到 epic 分支，再显式重跑 LOOP。
  - 两次保存以不同来源同时创建同一 epic 分支时，其待定来源被标记为未知，之后任何保存（包括重试）都不会认领远端已存在的该分支，而是在 `warnings` 中说明；请在远端删除它（按需先合并）后再保存。
- **epic 分支被删除时必须手动恢复**：平台不会从默认分支重新创建它；子需求运行在检出时直接失败（平台与远程执行机均如此，不会交给 Agent 兜底处理），错误包含 `base branch feature/epic-N does not exist on origin; it is not recreated automatically`。

### 能力注册表

| 方法 | 路径 |
|---|---|
| `GET`, `PUT` | `/api/agents` |
| `GET` | `/api/agents/{id}` |
| `DELETE` | `/api/agents/{id}` |
| `GET` | `/api/agents/{id}/revisions` |
| `GET` | `/api/agents/{id}/revisions/{revisionId}` |
| `POST` | `/api/agents/{id}/revisions/{revisionId}/restore` |
| `GET`, `PUT`, `DELETE` | `/api/rules` |
| `GET`, `PUT`, `DELETE` | `/api/skills` |
| `GET`, `PUT` | `/api/mcp-servers` |
| `POST` | `/api/mcp-servers/import` |
| `GET` | `/api/executors` |
| `GET`, `PUT`, `DELETE` | `/api/sandboxes` |

### 编排、运行与观测

| 方法 | 路径 |
|---|---|
| `GET`, `PUT` | `/api/workflows` |
| `GET`, `DELETE` | `/api/workflows/{id}` |
| `GET` | `/api/workflows/{id}/revisions` |
| `GET` | `/api/workflows/{id}/revisions/{revisionId}` |
| `POST` | `/api/workflows/{id}/revisions/{revisionId}/restore` |
| `POST` | `/api/workflows/{id}/publish` |
| `POST` | `/api/workflows/{id}/clone` |
| `GET` | `/api/workflow-metrics` |
| `GET` | `/api/analytics` |
| `GET` | `/api/observability/spec` |
| `GET`, `POST` | `/api/runs` |
| `GET`, `DELETE` | `/api/runs/{runId}` |
| `GET` | `/api/runs/{runId}/stream` |
| `GET` | `/api/runs/{runId}/wait` |
| `GET` | `/api/runs/{runId}/logs` |
| `GET` | `/api/runs/{runId}/logs.txt` |
| `GET` | `/api/runs/{runId}/telemetry` |
| `GET` | `/api/runs/{runId}/artifacts/{artifactId}` |
| `POST` | `/api/runs/{runId}/approve` |
| `POST` | `/api/runs/{runId}/pass` |
| `POST` | `/api/runs/{runId}/reject` |
| `POST` | `/api/runs/{runId}/retry` |
| `GET`, `POST` | `/api/runs/{runId}/workspace/restore` |
| `POST` | `/api/runs/{runId}/decline-retry` |
| `POST` | `/api/runs/{runId}/cancel` |
| `GET`, `POST`, `PUT` | `/api/schedule-jobs` |
| `DELETE` | `/api/schedule-jobs/{id}` |
| `POST` | `/api/schedule-jobs/{id}/run` |
| `POST` | `/api/schedule-jobs/{id}/enabled` |
| `GET` | `/api/schedule-job-executions` |

### 同步

| 方法 | 路径 |
|---|---|
| `GET`, `POST`, `PUT` | `/api/sync/config` |
| `POST` | `/api/sync/now` |
| `GET` | `/api/sync/logs` |
| `GET` | `/api/sync/status` |
| `POST` | `/api/sync/create` |

## 公共能力发现与 MCP

### `GET /api/capabilities`

返回 `200`：

```json
{
  "operations":[
    {"name":"projects_list","description":"List projects with secrets redacted","method":"GET","path":"/api/projects","readOnly":true}
  ],
  "mcp":{"streamableHttp":"/mcp","stdioCommand":"agentflow-mcp"}
}
```

`operations` 是同时供 HTTP 和 MCP 使用的能力清单。它明确排除了 signals、OTLP、lease 和沙箱维护。

```bash
curl -u "$AGENTFLOW_USER:$AGENTFLOW_PASS" \
  "$AGENTFLOW_URL/api/capabilities"
```

### `POST /mcp`

无状态 JSON-RPC 2.0 MCP 入口，请求体最大 4 MiB（`bundles_import` / `bundles_import_preview` 经 MCP 只能导入 4 MiB 以内的资产包，更大的请走 REST `/api/bundles/import`，上限 64 MiB），支持协议版本 `2024-11-05`、`2025-03-26`、`2025-06-18`，其他版本回落到 `2025-06-18`。支持：

- `initialize`、`ping`
- `tools/list`、`tools/call`
- `resources/list`、`resources/templates/list`、`resources/read`
- `notifications/*`（返回 HTTP `202`，无 JSON-RPC 响应）

`tools/list` 由 `/api/capabilities` 的 operation manifest 生成。`tools/call` 参数格式为：

```json
{"name":"issues_dispatch","arguments":{"path":{"id":"issue-1"},"query":{},"body":{"rerun":true}}}
```

底层 HTTP 2xx/非 2xx 分别映射为 tool result 的 `isError:false/true`；JSON 响应还放在 `structuredContent.data`，原 HTTP 状态在 `structuredContent.status`。制品和日志还可通过 `agentflow://runs/{runId}/artifacts/{artifactId}`、`agentflow://runs/{runId}/logs` 资源模板读取。

```bash
curl -u "$AGENTFLOW_USER:$AGENTFLOW_PASS" -X POST \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}' \
  "$AGENTFLOW_URL/mcp"
```

JSON-RPC 有响应时 HTTP 为 `200`，JSON 解析失败为 `400`；`GET /mcp` 和其他不支持的方法为 `405`。`DELETE /mcp` 返回 `204`，由于服务无状态，仅用于协议兼容，不会销毁会话。MCP 与公共 API 使用相同的部署级 Basic Auth。

## 明确不属于公共 API 的接口

以下实现细节不应被外部客户端当作稳定能力：

- `POST /api/runs/{runId}/signals`：Worker 向控制面上报 envelope 的内部入口。
- `POST /api/otel/v1/traces`：仅 loopback 可用的内部 OTLP 接收入口；即使启用了 Basic Auth，本机调用也可绕过 Basic Auth。
- run 中的 `ownerInstanceId`、`leaseUntil`、`executionGeneration`、`workspaceHost`、`workspaceRoot` 以及节点/运行的 `sandboxId`：实例 lease 和执行定位元数据，仅作不透明诊断字段。
- 沙箱回收、清理和生命周期操作：当前没有公共 HTTP 接口。`/api/sandboxes` 只管理沙箱配置模板，不执行回收。

因此，本套文档不提供 Worker signals、OTLP、lease 管理或沙箱回收的调用示例。
