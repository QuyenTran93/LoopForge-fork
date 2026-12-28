---
id: 2026-12-20-catalog-bundle-import-export
title: Import / export role (agent), LOOP (workflow), skill, rule, MCP server dưới dạng gói file
status: active
parent_issue: issue-1797741859467383857
plan_run: run-1797742284729672009
supersedes:
---
# Import / export role, LOOP, skill, rule, MCP server dưới dạng gói file

## Bối cảnh & phân tích

### Mục tiêu và người dùng
- **Mục tiêu:** xuất định nghĩa catalog (agent/role, workflow/LOOP, skill, rule, MCP server) ra **một file gói** và nhập gói đó vào instance/project khác (hoặc cùng instance) để chia sẻ, sao lưu, chuyển môi trường.
- **Người dùng:** project owner/maintainer (chuyển LOOP giữa project/instance), platform admin (sao lưu, chuyển môi trường), agent/AI qua agentflow MCP (tự động hoá).
- **Job-to-be-done:** "Tôi có một LOOP chạy tốt ở instance A; tôi muốn có nó ở project trống trên instance B, chỉ phải cấu hình lại secret."
- **Thước đo thành công:** round-trip LOOP → project trống chạy được (mock executor) sau khi cấu hình lại secret; quét gói không thấy secret; preview báo đúng trùng/thiếu phụ thuộc.

### Hiện trạng (khảo sát `origin/main` 29a68af5)
- Copy trong cùng instance: `POST /api/agents/:id/clone`, `POST /api/workflows/:id/clone` (`internal/httpapi/catalog.go`, `catalogHandlers`). Clone LOOP đã có logic đáng tái dụng: chặn ID trùng generic template (`GenericTemplateByWorkflow`), xoá `ExecutionRunnerID` khi đổi project, xoá `ProjectCredentialIDs`, chọn sandbox (`sandboxProfileId` / `autoSelectSandbox`, kiểm `CatalogVisible`). Clone agent có `cloneAgentMCPServers` (giữ MCP theo **key**, bỏ tham chiếu treo).
- MCP: `POST /api/mcp-servers/import` (`mcpHandlers.mcpImport`, `domain.ParseMCPImport`, `CatalogRepo.SaveMCPServers` — atomic trong 1 transaction); `GET/POST /api/mcp-market` (`marketHandlers`, ID cài theo `mcpInstallID(marketID, scope, owner)`). Mask secret: `domain.PublicMCPServer` (`MaskedSecretValue = "******"`, giữ nguyên tham chiếu `${secret:NAME}` / `Bearer ${secret:NAME}` vì không chứa literal).
- Chia sẻ trong instance: `catalog_sharing.go` (`ShareAgent`, `ShareAgentAssets`, `ShareSkill`, `privateWorkflowAgents`, `ShareWorkflow`) và shared schedule publish (`shared_schedule_assets.go`) — đều là đổi cờ `Shared` trên cùng DB, **không** có định dạng file.
- Revision: `CatalogRepo.snapshotRevision(kind, ...)` chỉ được gọi cho `agent` (trong `PutAgent`) và `workflow` (trong `putWorkflow`); bảng `definition_revisions.kind` là chuỗi tự do (`size:32`) ⇒ thêm kind `rule`/`skill`/`mcp` **không cần migration**.
- File nhị phân: skill (`skill_files`, ≤10 MiB/file, ≤64 MiB/skill), MCP (`mcp_files`, ≤1 MiB/file) — truy cập qua `SkillFileContents`, `PutSkillFiles`, `PutSkillSnapshot`, `MCPFileContents`, `PutMCPFiles`.
- API công khai + MCP: `application.PublicOperations()` là manifest chung; tool MCP sinh từ đó + schema trong `docs/api/openapi.yaml` (`internal/mcpserver/schema.go`); `docs/api/openapi_test.go` bắt buộc OpenAPI phủ mọi operation.
- Quyền ghi asset ở middleware: `deps.allowAssetWrite` (`internal/httpapi/project_write_access.go`) switch theo route.
- UI: vanilla JS nhúng trong Go (`web/`): agent `web/app/agents.js` (menu ⋯ có "复制"), LOOP `web/app/sops.js` (thẻ + menu ⋯) và `web/app/flows.js` (designer), rule/skill `web/app/assets.js` (list + detail head), MCP `web/app/mcp.js`; quy ước trong `design.md` (Harness UI, `afOpenDialog`, `hui-upload.js`, menu ⋯ một hành động chính).

### Phạm vi
**Trong phạm vi (đợt này):**
1. Export 1..n tài sản thuộc 5 loại; mặc định kèm toàn bộ phụ thuộc (LOOP → node agent + LOOP con `sop` → rule/skill/MCP của agent; rule global → giữ `workflowIds` trong gói), tuỳ chọn chỉ xuất tài sản đã chọn.
2. Định dạng gói một file JSON có `formatVersion`, manifest, checksum.
3. Không xuất secret; placeholder + yêu cầu cấu hình lại khi import; không xuất dữ liệu user/staff, run, issue.
4. Import 2 bước: preview (dry-run) và commit atomic; xử lý trùng ID: skip / rename (remap tham chiếu) / overwrite (tạo revision mới).
5. REST + agentflow MCP tool + OpenAPI; nút Export/Import trên list và detail của 5 loại.

**Ngoài phạm vi / backlog:** sandbox profile, schedule job, executor tuỳ chỉnh (chỉ báo thiếu), định dạng zip, ký số gói, xem lịch sử revision của rule/skill/MCP trên UI, generic template (platform) import ghi vào `generic_templates`.

**Non-goals:** không đồng bộ liên tục giữa instance; không xuất run/issue/knowledge/notification channel/credential/user; không thêm migrate/seed tự chạy.

### Domain model
```
Bundle (file)
 ├─ formatVersion: 1, kind: "loopforge.bundle", exportedAt, source {instance?, appVersion}
 ├─ manifest
 │   ├─ assets[]: {type, id, name, sha256, roots?: bool, dependsOn: [{type,id}]}
 │   ├─ files[]:  {assetType, assetId, path, size, sha256, mode}
 │   ├─ secrets[]: {ref, assetType, assetId, field ("headers"|"environment"), name, hint}
 │   └─ requirements[]: {kind: sandbox|executor|projectCredential|credentialEnv|mcpCredential|approvers|knowledge|notifications, assetType, assetId, detail}
 ├─ assets: {agents[], workflows[], rules[], skills[], mcpServers[]}   # domain.*Definition đã sanitize
 ├─ files:  {"skill/<id>/<path>": base64, "mcp/<id>/<path>": base64}
 └─ checksum: sha256 trên canonical JSON của {formatVersion, kind, manifest, assets, files}
```
Quan hệ tham chiếu cần remap: `WorkflowNode.AgentID`, `WorkflowNode.SOPWorkflowID`, `AgentDefinition.Rules/Skills` (ID), `AgentDefinition.MCPServers` (**key** MCP, `domain.MCPServerKey`), `RuleDefinition.WorkflowIDs`.
Sở hữu dữ liệu: mọi định nghĩa thuộc `CatalogRepo`; gói là DTO thuần domain, không lưu DB.

### Giả định
- Executor built-in (`claude-code`, `codex`, `codebuddy`, `mock`…) tồn tại trên mọi instance; executor không tồn tại ở đích → preview báo `missing` (blocking).
- Sandbox profile không nằm trong gói; import LOOP yêu cầu chọn `sandboxProfileId` đích hoặc `autoSelectSandbox` (giống clone).
- Checksum dùng để phát hiện hỏng/sửa tay, **không** chống giả mạo (không ký).

### Câu hỏi mở (đã đặt mặc định, owner xác nhận khi duyệt plan)
1. Định dạng: **một file JSON**, file nhị phân base64 inline (xem Quyết định).
2. Tái dụng format MCP market/publish: **không dùng chung envelope**, nhưng phần `assets.mcpServers` dùng đúng `domain.MCPServerDefinition` nên vẫn nạp được bằng `ParseMCPImport` (envelope `mcpServers`).
3. Sandbox profile, schedule job: **backlog**.
4. Secret lẫn trong văn bản tự do (prompt, hook script, rule content, skill file): mặc định **chặn export** (422 liệt kê vị trí) thay vì tự che — owner có thể chọn "tự che + cảnh báo" khi duyệt.

## Quyết định (2026-12-20, planner đề xuất — owner duyệt cùng plan)
| # | Quyết định | Phương án loại & lý do |
|---|---|---|
| Q1 | Một file JSON `<name>.loopforge-bundle.json`, `kind: "loopforge.bundle"`, `formatVersion: 1`; file skill/MCP mã hoá base64 trong `files`, giới hạn tổng gói 64 MiB (bằng giới hạn skill). | Zip: cần multipart + thư viện nén ở cả REST và MCP tool (MCP tool chỉ chuyển JSON body); nhị phân hiện có đều nhỏ (≤10 MiB/file). Zip để backlog (D6). YAML: không biểu diễn nhị phân gọn, dễ lệch canonical checksum. |
| Q2 | Checksum = sha256 trên canonical JSON (Go `json.Marshal` struct cố định thứ tự field, map key đã sort) của `{formatVersion, kind, manifest, assets, files}`; thêm sha256 từng asset và từng file trong manifest. | Hash cả file thô: hỏng khi người dùng format lại JSON. Ký số: cần quản lý key — backlog D6. |
| Q3 | `formatVersion` khác 1 → 400 `bundle_format_unsupported`; checksum sai → 400 `bundle_checksum_mismatch`; asset/file hash sai → 400 `bundle_asset_checksum_mismatch` kèm vị trí. | — |
| Q4 | Secret có cấu trúc: giá trị literal trong `MCPServerDefinition.Headers/Environment` thay bằng placeholder `${bundle-secret:<ref>}` và ghi vào `manifest.secrets`; tham chiếu `${secret:NAME}` (env nền tảng) giữ nguyên. Bỏ hẳn: `OwnerUserID`, `ProjectID`, `Shared`, `Sharing`, `Owner`, `ExecutionRunnerID` (agent + node), `ProjectCredentialIDs`, `Approvers.UserIDs`, `Notifications` (agent/LOOP/node), `KnowledgeRefs`, mọi field runtime của LOOP (`Group*`, `SOPCheckpoint`, `TaskTitle`, `CollaborationMode`), `UpdatedAt/CreatedAt`, `Revision/PublishedRevision`. Những chỗ bị bỏ mà LOOP cần để chạy → `manifest.requirements`. | Mask `******` như API: không phân biệt được với giá trị thật khi import, và `RestoreMaskedMCPSecrets` sẽ xoá key ⇒ mất thông tin cần cấu hình. |
| Q5 | Quét secret toàn gói khi export (regex: `Bearer <literal>`, `ghp_/gho_/github_pat_`, `glpat-`, `sk-`/`sk-ant-`, `AKIA…`, `-----BEGIN … PRIVATE KEY-----`, `xox[bp]-`, `password=`/`token=` literal…), trừ placeholder đã sinh. Có phát hiện trong văn bản tự do → **422 `bundle_secret_detected`** liệt kê `{assetType, assetId, field, line}`; không tự sửa nội dung. Cùng bộ quét chạy lại khi import (chỉ cảnh báo). | Tự che: có thể làm hỏng prompt/script mà người dùng không biết — để owner chọn (câu hỏi mở 4). |
| Q6 | Import 2 endpoint cùng body: `POST /api/bundles/import/preview` (không ghi) và `POST /api/bundles/import` (ghi). Commit tính lại preview phía server; nếu còn mục `conflict` chưa có quyết định / `missing` / `forbidden` / secret bắt buộc chưa có → 409/400, không ghi gì. | Token preview lưu server: thêm state, không cần vì tính lại rẻ. |
| Q7 | Trùng ID: `skip` (dùng bản có sẵn ở đích, tham chiếu trỏ về bản đích), `rename` (`newId`, remap mọi tham chiếu trong gói; MCP đổi **key**), `overwrite` (ghi đè; agent/LOOP dùng đường `PutAgent`/`putWorkflow` sẵn có ⇒ tự snapshot revision; rule/skill/MCP: gọi `snapshotRevision("rule"|"skill"|"mcp", …)` trước khi ghi — chỉ trong đường import). ID trùng generic template → chỉ cho `rename`/`skip`. | Snapshot rule/skill/MCP trong mọi `Put*`: đổi hành vi toàn cục, ngoài phạm vi. |
| Q8 | Atomic: `CatalogRepo.ImportBundle` chạy toàn bộ ghi (định nghĩa + skill/MCP files + revision) trong một `DB.Transaction` theo pattern sẵn có (`catalog := *r; catalog.deps = &deps{DB: tx}`). | Ghi từng asset qua API: không atomic. |
| Q9 | Scope đích: `target.projectId` bắt buộc với scope `project`; `target.shared=true` đi qua quy tắc chia sẻ sẵn có (`ShareAgentAssets`, `ValidateWorkflowSharing`); scope `personal` chỉ áp cho MCP (ID theo `mcpInstallID`). Quyền: export cần quyền đọc từng asset (`CatalogVisible` + `requireProjectReader`); import cần `requireProjectWriter(target.projectId)`, shared cần thêm điều kiện như share hiện tại; ghi đè cần quyền ghi asset đang tồn tại. | — |
| Q10 | Handler mới `bundleHandlers` (`internal/httpapi/bundles.go`), logic thuần trong `internal/domain/bundle*.go`, lưu trữ trong `CatalogRepo` (`internal/repo/catalog_bundle.go`). Không thêm migration. | Gắn vào `catalogHandlers`: vi phạm `AGENTS.md` (domain mới → handler riêng). |
| Q11 | Phạm vi đợt này: D1–D3 `todo`; sandbox/schedule/zip+ký/UI revision rule-skill-MCP: backlog. | — |

## Architecture note
**Hình dạng mục tiêu (đúng repo hiện tại):** frontend là UI tĩnh (`web/`, vanilla JS nhúng qua `web/embed.go`) chỉ gọi REST; toàn bộ nghiệp vụ ở backend Go (`internal/httpapi` → `internal/domain` → `internal/repo`). Không đưa business/DB vào UI.

```
web/app/bundles.js (dialog export, wizard import)  ──REST──►  internal/httpapi/bundles.go  (bundleHandlers: authz, HTTP mapping)
agentflow MCP tools (bundles_*)  ──PublicOperations──┘            │
                                                                  ▼
                                   internal/domain/bundle.go        (types, canonical checksum, verify)
                                   internal/domain/bundle_sanitize.go (strip/placeholder, secret scan)
                                   internal/domain/bundle_plan.go   (preview: classify, remap, requirements) — pure, không I/O
                                                                  ▼
                                   internal/repo/catalog_bundle.go  (CatalogRepo.BundleSources đọc closure; ImportBundle ghi atomic)
```
- **Contract:** 3 operation mới trong `application.PublicOperations()` + `docs/api/openapi.yaml`:
  - `bundles_export` — `POST /api/bundles/export` body `{items:[{type,id}], includeDependencies?:bool=true, projectId?:string}` → `Bundle` (JSON; `?download=1` thêm `Content-Disposition`).
  - `bundles_import_preview` — `POST /api/bundles/import/preview` (ReadOnly) body `{bundle, target:{projectId, shared?, mcpScope?:"project"|"personal", sandboxProfileId?, autoSelectSandbox?}, decisions?:{"<type>/<id>":{action:"skip"|"rename"|"overwrite", newId?}}, secrets?:{"<ref>":string}}` → `{items:[{type,id,targetId,status:"create"|"conflict"|"overwrite"|"rename"|"skip"|"missing"|"forbidden"|"reserved", reasons[]}], secrets:[{ref,…,provided}], requirements[], warnings[], ok:bool}`.
  - `bundles_import` — `POST /api/bundles/import` cùng body → `{created[], overwritten[{type,id,revisionId}], skipped[], requirements[]}`; lỗi trả mã `bundle_*`.
  - Type tài sản dùng chuỗi `agent|workflow|rule|skill|mcp` (bundle dùng `workflow` cho LOOP thay vì `sop` của `AssistantReference.Type`, để khớp tên route `/api/workflows`).
- **Tương thích & versioning:** `formatVersion` integer; v1 reader chỉ chấp nhận 1. Thêm field tuỳ chọn không tăng version; đổi nghĩa/loại bỏ field ⇒ tăng version + reader nâng cấp. Payload asset là `domain.*Definition` JSON hiện tại ⇒ field mới của domain tự đi theo; field lạ khi import bị Go bỏ qua.
- **Ổn định vs thay đổi:** ổn định: envelope, manifest, mã lỗi `bundle_*`, tên operation. Có thể đổi ở v2: thêm loại `sandbox`/`schedule`, zip, chữ ký.
- **Tái dụng:** `domain.MCPServerKey`, `mcpInstallID`, `ValidateMCPServer`, `ValidateWorkflowDAG`/`putWorkflow`, `PutAgent`, `PutSkillSnapshot`/`PutSkillFiles`, `PutMCPFiles`, `snapshotRevision`, `GenericTemplateByWorkflow`, logic chọn sandbox của clone LOOP (tách thành helper package-level dùng chung, không gọi chéo handler), `afOpenDialog`, `hui-upload.js`, menu ⋯ hiện có.
- **Clean-code & nợ:** cho phép v1 giới hạn tổng gói 64 MiB và tính lại preview mỗi lần commit; trigger trả nợ: có yêu cầu gói >64 MiB → D6 (zip/stream). Không chấp nhận: gắn method vào `Server`/`catalogHandlers`, ghi DB ngoài `CatalogRepo`, logic remap nằm trong handler.
- **Rủi ro & giảm thiểu:** xem mục Rủi ro.

## Hạng mục
### Checklist
| Dn | Tiêu đề | Size | Trạng thái | Lý do (bắt buộc nếu backlog/dropped) | Lý do tách (bắt buộc nếu S) | Deps |
|---|---|---|---|---|---|---|
| D1 | Định dạng gói + Export (domain, API, MCP, OpenAPI, nút Export trên 5 loại tài sản) | L | todo | — | — | — |
| D2 | Import backend: preview dry-run, skip/rename/overwrite, secret, atomic, round-trip test | L | todo | — | — | D1 |
| D3 | Import UI: wizard nhập gói trên list/detail 5 loại tài sản + tài liệu | M | in-review | — | — | D2 |
| D4 | Sandbox profile trong gói | M | done (review) | owner đã quyết: xuất Dockerfile + file build-context; env native qua placeholder | — | D2 |
| D5 | Schedule job trong gói | M | backlog | để giai đoạn sau (v2) — mặc định của yêu cầu; job tham chiếu issue/user nên cần owner quyết phạm vi | — | D2 |
| D6 | Gói zip/stream cho gói >64 MiB + ký số gói | M | backlog | tuỳ chọn / nice-to-have — chỉ cần khi có gói vượt giới hạn hoặc yêu cầu chống giả mạo | — | D2 |
| D7 | UI xem/khôi phục revision của rule/skill/MCP (revision do ghi đè import tạo ra) | M | backlog | tuỳ chọn / nice-to-have — revision đã được lưu ở D2, UI xem thêm sau | — | D2 |

Ghi chú tách D1/D2/D3: mỗi phần ước ~800–1100 dòng (kể cả test); gộp export+import (backend + UI) > 2500 dòng, quá rộng cho một lần review. D2 và D3 tách vì wizard import (5 trang + upload + bảng quyết định + nhập secret) riêng đã ~600–800 dòng; D3 tiêu thụ contract đã merge của D2.

### D1 — Định dạng gói + Export
- **Trạng thái:** todo
- **Goal:** định nghĩa định dạng gói v1 và cho phép xuất 1..n tài sản (kèm/không kèm phụ thuộc) qua REST, MCP tool và nút Export trên UI, bảo đảm gói không chứa secret.
- **Acceptance Criteria:**
  1. `POST /api/bundles/export` với `items=[{type:"workflow",id:X}]` (mặc định `includeDependencies=true`) trả gói chứa LOOP X, mọi LOOP con (`sop` node, đệ quy, chống vòng), mọi agent của node, mọi rule/skill/MCP mà các agent tham chiếu; `manifest.assets[].dependsOn` đúng.
  2. `includeDependencies=false` → chỉ các tài sản đã chọn; tham chiếu ra ngoài gói được liệt kê trong `manifest.assets[].dependsOn` với `external:true`.
  3. Gói có `formatVersion:1`, `kind:"loopforge.bundle"`, `checksum` khớp hàm `domain.BundleChecksum`; sha256 từng asset và từng file đúng; file skill/MCP (nhị phân) được base64 và giải mã lại khớp byte.
  4. Không còn: giá trị literal trong MCP `headers/environment` (thay bằng `${bundle-secret:<ref>}` + `manifest.secrets`), `ownerUserId`, `projectId`, `shared`, `executionRunnerId`, `projectCredentialIds`, `approvers.userIds`, `notifications`, `knowledgeRefs`, field runtime LOOP; các phần bị bỏ mà cần để chạy xuất hiện trong `manifest.requirements` (sandbox, executor, projectCredential, credentialEnv, MCP `authType/credentialKind`).
  5. Test quét gói: fixture có MCP header `Authorization: Bearer abc123…`, env `API_KEY=sk-…`, LOOP có project credential, node có approvers ⇒ JSON gói không chứa bất kỳ chuỗi secret/ID user nào của fixture.
  6. Văn bản tự do chứa secret (vd prompt có `ghp_…`) → 422 `bundle_secret_detected` liệt kê `{assetType, assetId, field}`.
  7. Không có quyền đọc một item → 403; item không tồn tại → 404; generic template LOOP xuất được (resolve qua `CatalogRepo.Workflow`).
  8. Tool MCP `bundles_export` có trong `PublicOperations`, OpenAPI có schema `Bundle`, `docs/api/openapi_test.go` pass.
  9. UI: nút/menu "Export" ở list (menu ⋯ / toolbar chọn nhiều nếu list có chọn) và detail của agent, LOOP (thẻ ⋯ + designer), rule, skill, MCP; dialog có checkbox "Kèm phụ thuộc" (mặc định bật) và tải file `<name>.loopforge-bundle.json`; lỗi 422 hiển thị danh sách vị trí secret.
- **Files:**
  - `internal/domain/bundle.go` (mới: types `Bundle`, `BundleManifest`, `BundleAssetRef`, `BundleSecretRef`, `BundleRequirement`, `BundleChecksum`, `VerifyBundle`, hằng `BundleFormatVersion`, mã lỗi)
  - `internal/domain/bundle_sanitize.go` (mới: `SanitizeAgentForBundle`, `SanitizeWorkflowForBundle`, `SanitizeMCPForBundle`…, `ScanBundleSecrets`)
  - `internal/domain/bundle_test.go`, `internal/domain/bundle_sanitize_test.go` (mới)
  - `internal/repo/catalog_bundle.go` (mới: `CatalogRepo.BundleClosure(items, includeDeps) (BundleSources, error)` đọc định nghĩa + file contents)
  - `internal/repo/catalog_bundle_test.go` (mới)
  - `internal/httpapi/bundles.go` (mới: `type bundleHandlers struct{ *deps }`, `export`)
  - `internal/httpapi/bundles_test.go` (mới)
  - `internal/httpapi/server.go` (field `bundles *bundleHandlers`, wiring, route)
  - `internal/application/operations.go`, `docs/api/openapi.yaml`
  - `web/app/bundles.js` (mới: `openBundleExportDialog(items)`), `web/index.html` (script tag), danh sách bundle file của web nếu có test liệt kê (`web/app_bundle_test.go`)
  - `web/app/agents.js`, `web/app/sops.js`, `web/app/flows.js`, `web/app/assets.js`, `web/app/mcp.js` (thêm mục Export)
  - `web/bundles_export_test.go` + `web/bundles_export_test.js` (mới, node fake DOM như các test hiện có)
  - `design.md` (mục "Gói tài sản: Export/Import" — vị trí nút, dialog)
- **Cách làm chính:**
  - Domain thuần: sanitize trên bản copy; placeholder ref = `<mcpKey>.<headers|environment>.<NAME>`; giá trị dạng `${secret:…}` giữ nguyên. Checksum canonical: marshal struct `bundleChecksumInput` (không chứa `checksum`).
  - Closure: BFS trên đồ thị `workflow → node.AgentID / node.SOPWorkflowID`, `agent → Rules/Skills (ID), MCPServers (key → resolve qua MCP hiển thị cho người gọi, ưu tiên project của asset nguồn)`, rule global giữ `WorkflowIDs` ∩ gói. Rule/skill generic: `GenericRuleByID`/`GenericSkillByID`.
  - Handler kiểm quyền đọc từng asset trong closure (bỏ qua dependency người gọi không đọc được → 403 nếu `includeDependencies` yêu cầu nó; thông báo rõ asset nào).
  - Export là read-only: route POST nhưng **không** thêm vào `allowAssetWrite`; đảm bảo middleware ghi không chặn nhầm (thêm case trả true + kiểm tra trong handler).
  - Nếu diff vượt ~1000 dòng: tách phần nút Export trên 5 trang (`web/app/agents.js`, `sops.js`, `flows.js`, `assets.js`, `mcp.js`) sang MR tiếp theo của cùng issue; contract/backend + `bundles.js` + dialog trên trang LOOP vẫn ở MR đầu.
- **Test cần có:** unit domain (checksum ổn định khi đổi thứ tự key map, verify sai checksum, sanitize từng loại, scanner dương/âm tính, placeholder không bị scanner báo); repo closure (LOOP lồng `sop`, vòng, rule global, MCP theo key, generic template); httpapi (quyền, 404, 422, `includeDependencies=false`, quét toàn gói không còn secret fixture, **thành viên project chỉ có quyền đọc vẫn export được — middleware ghi không chặn**); OpenAPI test; web test dialog export.
- **Deps:** —
- **Size:** L (~1000 dòng)
- **Lane:** contract + backend + ui
- **Architecture fit:** domain mới → `bundleHandlers` riêng; đọc dữ liệu qua `CatalogRepo`; UI chỉ gọi REST.
- **Ngoài phạm vi:** import/preview (D2), wizard import UI (D3), sandbox/schedule (D4/D5).

### D2 — Import backend: preview, quyết định trùng, secret, atomic
- **Trạng thái:** todo
- **Goal:** nhập gói vào project/scope đích qua preview dry-run và commit atomic, xử lý trùng ID (skip/rename/overwrite), thiếu phụ thuộc và secret; có REST + MCP tool + OpenAPI.
- **Acceptance Criteria:**
  1. Gói `formatVersion≠1` → 400 `bundle_format_unsupported`; checksum tổng sai → 400 `bundle_checksum_mismatch`; asset/file hash sai → 400 `bundle_asset_checksum_mismatch` (nêu asset/file); vượt 64 MiB → 413.
  2. Preview trả từng asset với `status`: `create` (chưa có ở đích), `conflict` (ID/MCP key đã tồn tại trong phạm vi đích, chưa có quyết định), `overwrite`/`rename`/`skip` (đã có quyết định), `reserved` (trùng generic template — chỉ cho rename/skip), `missing` (phụ thuộc không có trong gói và không có ở đích, kể cả executor/sandbox), `forbidden` (không đủ quyền ghi/ghi đè); kèm `secrets[]` (provided true/false) và `requirements[]`. Preview **không ghi** gì (test so số dòng các bảng catalog + `definition_revisions` trước/sau).
  3. `rename` một agent `a1→a1-copy`: mọi node LOOP trong gói trỏ `a1-copy`; rename skill/rule cập nhật `agent.skills/rules`; rename MCP đổi key và cập nhật `agent.mcpServers`; rename LOOP cập nhật `SOPWorkflowID` của LOOP cha và `rule.workflowIds`. `skip` ⇒ tham chiếu trỏ bản có sẵn ở đích.
  4. `overwrite` agent/LOOP tạo revision mới (`GET /api/agents/:id/revisions`, `/api/workflows/:id/revisions` có thêm 1 bản = nội dung cũ); overwrite rule/skill/MCP ghi `definition_revisions` kind `rule`/`skill`/`mcp` chứa nội dung cũ; overwrite LOOP không lỗi "revision conflict".
  5. Atomic: một asset lỗi validate (vd LOOP DAG sai ở asset cuối) ⇒ 4xx và không có asset/file/revision nào được ghi.
  6. Secret: MCP có `${bundle-secret:ref}` — nếu `secrets[ref]` được cung cấp thì lưu giá trị đó; nếu không thì bỏ key đó, asset vẫn tạo và `requirements` báo "cần cấu hình lại"; không bao giờ lưu chuỗi `${bundle-secret:` vào DB.
  7. Scope: `target.projectId` gán cho mọi asset; `shared=true` áp quy tắc chia sẻ hiện có; MCP `mcpScope=personal` dùng cùng quy tắc ID với `mcpInstallID(key, "personal", userID)` — chuyển hàm này từ `internal/httpapi/mcp_market.go` sang `internal/domain` (ví dụ `domain.MCPInstallID`, `mcp_market.go` gọi lại) để repo không phụ thuộc httpapi; ID tính trước khi gọi repo; người không phải writer của project đích → 403. LOOP cần sandbox: dùng `target.sandboxProfileId` (kiểm `CatalogVisible`) hoặc `autoSelectSandbox`.
  8. **Round-trip test:** tạo LOOP (2 node agent mock executor, agent có rule + skill có file nhị phân + MCP http có Bearer literal) ở project A → export → import vào project B trống với `secrets` cung cấp lại → dispatch run LOOP ở B chạy hết node với mock executor; skill file byte-identical; header MCP ở B bằng giá trị secret mới.
  9. Tool `bundles_import_preview` (ReadOnly) và `bundles_import` có trong `PublicOperations` + OpenAPI; test OpenAPI/MCP schema pass.
- **Files:**
  - `internal/domain/bundle_plan.go` (mới: `PlanBundleImport(bundle, targetState, decisions) ImportPlan` thuần — classify, remap `RemapBundleIDs`, resolve placeholder) + `internal/domain/bundle_plan_test.go`
  - `internal/domain/bundle.go` (bổ sung type request/response import, mã lỗi)
  - `internal/repo/catalog_bundle.go` (thêm `CatalogRepo.BundleTargetState(...)`, `CatalogRepo.ImportBundle(plan) (ImportResult, error)` trong một transaction; snapshot revision rule/skill/mcp khi overwrite)
  - `internal/repo/catalog_bundle_test.go`
  - `internal/httpapi/bundles.go` (`importPreview`, `importCommit`), `internal/httpapi/bundles_test.go`, `internal/httpapi/bundles_roundtrip_test.go` (mới)
  - `internal/httpapi/catalog.go` (chỉ tách logic chọn sandbox của clone LOOP thành helper package-level để tái dụng — không đổi hành vi clone)
  - `internal/domain/mcp_install_id.go` (mới, nhận `MCPInstallID` chuyển từ httpapi) + test + `internal/httpapi/mcp_market.go` (gọi hàm domain, không đổi hành vi)
  - `internal/httpapi/project_write_access.go` (case cho `/api/bundles/import`: `requireProjectWriter(target.projectId)` / personal)
  - `internal/httpapi/server.go` (route), `internal/application/operations.go`, `docs/api/openapi.yaml`
- **Cách làm chính:** handler: decode + `domain.VerifyBundle` → đọc `BundleTargetState` (asset trùng theo ID/MCP key trong scope đích, generic IDs, executor/sandbox tồn tại, quyền ghi từng asset trùng qua helper quyền hiện có) → `domain.PlanBundleImport` → preview trả plan; commit: nếu `!plan.OK` → 409 kèm plan; else `repo.ImportBundle(plan)`. Thứ tự ghi trong tx: MCP → rule → skill (+files) → agent → workflow (LOOP con trước LOOP cha); LOOP `status` giữ như nguồn, nếu `published` thì ghi qua đường publish trong cùng tx. Overwrite: đặt `Revision = old.Revision` cho workflow; giữ `ProjectID` theo `KeepCatalogProjectID`.
- **Test cần có:** unit plan (mọi status, remap đầy đủ 5 loại tham chiếu, placeholder, reserved, cycle `sop`); repo (atomic rollback với lỗi ở asset cuối, revision rule/skill/mcp/agent/workflow khi overwrite, file skill/MCP ghi trong tx); httpapi (mã lỗi format/checksum/size, quyền 403, preview không ghi, commit 409 khi còn conflict); round-trip (AC8).
- **Deps:** D1
- **Size:** L (~1000 dòng)
- **Lane:** backend + contract
- **Architecture fit:** ghi chỉ qua `CatalogRepo` trong một transaction; logic remap thuần domain; handler `bundleHandlers`; không migration (kind revision là chuỗi).
- **Ngoài phạm vi:** UI import (D3), UI xem revision rule/skill/MCP (D7), sandbox/schedule (D4/D5).

### D3 — Import UI + tài liệu
- **Trạng thái:** in-review (wizard trong `web/app/bundles.js` + `web/app/bundles.css`, tài liệu `docs/catalog-bundles.md`). Đã chốt khi làm: wizard dùng modal riêng `#bundleImportModal` (afOpenDialog chỉ là hộp xác nhận nhỏ, dùng cho xác nhận bỏ khi đóng); nút Import đặt ở page header của 4 trang (rule/skill dùng chung nút, ẩn ở sandbox); requirement MCP → trang MCP, credential → trang quản lý credential; sau import tải lại danh sách các loại đã ghi (danh sách là toàn cục, lọc theo project ở client).
- **Goal:** người dùng nhập gói từ trang list/detail của 5 loại tài sản qua wizard: chọn file → chọn đích → xem preview và quyết định trùng → nhập secret → xác nhận.
- **Acceptance Criteria:**
  1. Nút "Import" trên toolbar list của agent, LOOP (`#sopsView`), rule, skill, MCP mở cùng một wizard (`openBundleImportWizard({defaultType})`); dùng `hui-upload.js` nhận `.json`, đọc client-side và gửi `bundle` nguyên văn.
  2. Bước đích: chọn project (mặc định project hiện tại, chỉ project người dùng có quyền ghi), công tắc "Chia sẻ", scope MCP (project/personal), sandbox cho LOOP (hoặc tự chọn).
  3. Bước preview: bảng asset (loại, ID, tên, trạng thái badge theo `design.md`), với `conflict` có selector skip/rename/overwrite (rename mở ô nhập ID mới, gợi ý `<id>-copy`), `reserved` không có overwrite; `missing`/`forbidden` hiển thị lý do và khoá nút Import; mỗi thay đổi quyết định gọi lại preview.
  4. Bước secret: liệt kê `secrets[]` (asset, field, tên) với input password; để trống được phép và hiển thị "cần cấu hình lại sau".
  5. Lỗi `bundle_format_unsupported` / `bundle_checksum_mismatch` / 413 hiển thị thông báo rõ ràng (vi/en/zh theo `lfT`).
  6. Thành công: toast tóm tắt tạo/ghi đè/bỏ qua, danh sách requirements còn phải làm (link tới trang MCP/credential), refresh list tương ứng.
  7. Tài liệu người dùng `docs/catalog-bundles.md` (định dạng, bảo mật, quy trình) và cập nhật `design.md`.
- **Files:** `web/app/bundles.js` (wizard), `web/app/agents.js`, `web/app/sops.js`, `web/app/assets.js`, `web/app/mcp.js` (nút Import), `web/index.html` (nếu cần container), CSS trong `web/app/harness-ui.css` hoặc `web/app/bundles.css` (mới, đăng ký embed), `web/bundles_import_test.go` + `web/bundles_import_test.js` (mới), `design.md`, `docs/catalog-bundles.md` (mới).
- **Cách làm chính:** state wizard cục bộ trong `bundles.js`; gọi `POST /api/bundles/import/preview` mỗi lần đổi đích/quyết định (debounce), commit `POST /api/bundles/import`; dùng `afOpenDialog`, Harness Selector, Status Badge.
- **Test cần có:** web test node fake DOM: render từng bước, conflict → chọn rename gửi đúng `decisions`, khoá nút khi `missing`, hiển thị lỗi checksum; `go test ./web -run 'TestAppBundleFilesAreEmbeddedAndListed|TestAppJSParses|Hui|NoNativeDialogs'`.
- **Deps:** D2 (và D1 cho `bundles.js`)
- **Size:** M (~700 dòng)
- **Lane:** ui + docs
- **Architecture fit:** UI-only, không logic nghiệp vụ (phân loại/remap do server làm); tái dụng component Harness.
- **Ngoài phạm vi:** UI revision rule/skill/MCP (D7).

### D4 — Sandbox profile trong gói
- **Trạng thái:** done (chờ review) — owner đã quyết: xuất Dockerfile + file build-context (giới hạn 1 MiB/file, 8 MiB/sandbox, quét secret); mọi giá trị env sandbox (kể cả không phải secret) thành `${bundle-secret:<sandboxId>.environment.<NAME>}` + `manifest.secrets`, không xuất giá trị thật; `includeSandbox` mặc định false.
- **Quyết định đã chốt khi làm:** `assets.sandboxes` là field `omitempty` của format v1 (gói cũ giữ nguyên checksum); file build-context là chuỗi inline trong `dockerfile.files`, không dùng `manifest.files`/`Bundle.Files`; LOOP chỉ giữ `sandboxProfileId` khi sandbox nằm trong gói; import ghi sandbox vào `target.projectId` trước LOOP trong cùng transaction; `target.sandboxProfileId`/`autoSelectSandbox` nếu có thì thắng sandbox trong gói; overwrite sandbox không tạo revision; sandbox mặc định nền tảng (`generic-docker`) không bao giờ xuất; secret env chưa nhập bị bỏ khỏi env + requirement `secret` (giống MCP).
- Goal: thêm type `sandbox` vào gói, LOOP kéo theo sandbox của nó. AC: export/import sandbox docker (Dockerfile + files) và native (env qua placeholder). Files: `internal/domain/bundle*.go`, `internal/repo/catalog_bundle.go`, `web/app/bundles.js`, `web/app/assets.js`. Test: round-trip sandbox. Deps: D2. Size: M. Lane: backend+ui. Ngoài phạm vi: schedule (D5).

### D5 — Schedule job trong gói
- **Trạng thái:** backlog — để giai đoạn sau (v2); job tham chiếu issue/người phụ trách/kênh thông báo nên cần owner quyết phần nào được xuất.
- Goal: xuất/nhập schedule job (tắt sẵn sau import). AC: job import ở trạng thái disabled, tham chiếu LOOP/agent remap. Files: `internal/domain/bundle*.go`, `internal/repo/catalog_bundle.go`, `web/app/shared-schedules.js`. Deps: D2. Size: M. Lane: backend+ui.

### D6 — Gói zip/stream và ký số
- **Trạng thái:** backlog — tuỳ chọn / nice-to-have; chỉ cần khi gói vượt 64 MiB hoặc cần chống giả mạo.
- Goal: hỗ trợ `.loopforge-bundle.zip` (manifest.json + files/) và chữ ký tuỳ chọn. AC: zip và JSON cùng `formatVersion` cho kết quả import giống nhau. Files: `internal/domain/bundle*.go`, `internal/httpapi/bundles.go`, `docs/api/openapi.yaml`. Deps: D2. Size: M. Lane: backend+contract.

### D7 — UI revision cho rule/skill/MCP
- **Trạng thái:** backlog — tuỳ chọn / nice-to-have; revision đã được lưu ở D2.
- Goal: xem và khôi phục revision kind `rule`/`skill`/`mcp` (endpoint + `web/app/revisions.js`). AC: sau overwrite import, detail rule/skill/MCP hiện "Lịch sử" và restore được. Files: `internal/httpapi/catalog.go`, `internal/httpapi/mcp.go`, `internal/repo/catalog.go`, `web/app/revisions.js`, `web/app/assets.js`, `web/app/mcp.js`. Deps: D2. Size: M. Lane: backend+ui.

## Rủi ro & nợ kỹ thuật
| Rủi ro | Giảm thiểu |
|---|---|
| Lọt secret trong văn bản tự do (prompt, hook, rule, file skill) | Scanner chạy trên toàn gói khi export (chặn 422) và khi import (cảnh báo); test fixture quét gói; field có cấu trúc luôn qua placeholder. Không thể bảo đảm 100% với văn bản tự do ⇒ ghi trong `docs/catalog-bundles.md`. |
| Remap thiếu tham chiếu khi domain thêm field tham chiếu mới | Remap tập trung một hàm `RemapBundleIDs` + test bảng liệt kê mọi field tham chiếu; comment ở struct domain trỏ tới hàm. |
| MCP ID có hậu tố scope/owner ⇒ trùng theo key chứ không theo ID | Conflict MCP xác định theo key trong scope đích; ID mới sinh bằng `mcpInstallID`. |
| Overwrite LOOP đang có run | Run giữ `WorkflowSnapshot` riêng (như `DeleteWorkflow`) — không ảnh hưởng run cũ; ghi rõ trong preview cảnh báo. |
| Transaction lớn (skill files nhiều MB) trên MySQL | Giới hạn 64 MiB/gói; nếu cần lớn hơn → D6. |
| Chạy LOOP ở đích thiếu sandbox/executor/credential | Preview `missing` + `requirements`; round-trip test chứng minh đường chạy. |
| Nợ: preview tính lại khi commit (tốn lần đọc) | Chấp nhận; trigger trả nợ: gói lớn gây chậm đo được. |

## Liên quan (plan/proposal/PR trước)
- Không có plan/proposal trước về export/import catalog (đã đọc `docs/plans/README.md`, `docs/plans/*.md`, `docs/proposals/*` trên `origin/main` 29a68af5).
- Tái dụng quyết định/thiết kế sẵn có: clone LOOP/agent (`internal/httpapi/catalog.go`, `mcp_key_clone_test.go` — MCP theo key), import MCP atomic (`mcpImport`, `SaveMCPServers`), mask secret MCP (`domain/mcp_masking.go`), chia sẻ asset (`repo/catalog_sharing.go`), shared schedule publish (`docs/api/shared-schedules.md`) — không dùng chung envelope vì đó là chia sẻ trong instance.
- Quy tắc kiến trúc: `AGENTS.md` (repo/handler/migration).
