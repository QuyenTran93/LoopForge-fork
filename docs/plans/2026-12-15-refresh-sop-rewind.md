---
id: 2026-12-15-refresh-sop-rewind
title: Cập nhật LOOP sau quyết định routing bằng cách quay về một node trước đó (rewind + refresh-sop)
status: active
parent_issue: issue-1797268130132362740
plan_run: run-1797268254280869729
supersedes:
---
# Cập nhật LOOP sau quyết định routing bằng cách quay về một node trước đó

## Bối cảnh & phân tích

**Sự cố gốc.** Run `run-1797172689945586672` (project `dockfleet`, LOOP `implement` v14) đang `waiting` ở `ci-gate` (runner offline). `vote-route` đã ghi `RouteDecision` = `skip`. Bấm "更新为最新 LOOP" → `POST /api/runs/{id}/refresh-sop` → `Engine.RefreshRunSOP` (`internal/engine/run_ops.go`) trả `cannot refresh SOP after a routing decision; start a new run` vì **còn bất kỳ** node có `RouteDecision`. Lối thoát duy nhất là tạo run mới → mất spec/implement/review-*/deliver và workspace.

**Người dùng / JTBD.** Operator/approver của run: "LOOP vừa được sửa (vd thêm bước CI khác), tôi muốn run hiện tại đi tiếp trên LOOP mới mà không làm lại các bước đã xong".

**Vì sao chặn tồn tại (giữ nguyên lý do).** `RouteDecision` lưu key cạnh (`id:`/`index:`) của graph đã đóng băng; giữ nó khi thay graph có thể kích hoạt nhầm nhánh. Vì vậy cách an toàn là **xóa mọi `RouteDecision` sẽ bị ảnh hưởng trước khi thay graph** — tức reset node routing đó (và downstream) về `pending` để nó tự quyết lại trên graph mới.

**Hiện trạng code liên quan (đã đọc trên `origin/main` 4ea63168).**
- `RefreshRunSOP`: yêu cầu run dừng (`waiting` hoặc terminal, không có node active), acquire lease, chặn khi có `RouteDecision`, chặn route value đang chờ (`waiting_approval` + `GateResult.Route`) trên nguồn có điều kiện, `missingRouteDecision(latest, r)`, thêm node mới `pending`, giữ sandbox/runner binding, ghi event `run.workflow_refreshed`. **Không** đổi trạng thái run (không tự chạy tiếp).
- `Reject(targetId)`: reset target + `descendants` (xóa `RouteDecision`, `GateResult`, `Output`…), `ReworkCount++` cho target, ràng buộc: target không downstream của node đang chờ, `workflowUpstreamSucceeded`, `guardRoutingRoleDrift`, `MaxReworks` của node yêu cầu; rồi đặt `r.Status = "running"` và persist → scheduler chạy ngay.
- `RetryContext(nodeID)` ("从这里重跑" ở UI): logic reset tương tự, cộng xử lý workspace đã thu hồi (`restoreCheckpointBeforeExecution`), cũng chuyển run sang `running`.
- UI: `refreshRunSOP` (`web/app/approvals.js`) chỉ `afConfirm` + toast lỗi; "取消运行" (`web/app/runs.js`) chỉ cancel; `runNodeChoices`/`canRerunFromHere` (`web/app/issues.js`) tính node rerun được ở client.

**Phát hiện quyết định thiết kế.** Không thể ghép "gọi reject rồi gọi refresh-sop" từ UI: `Reject` đặt run `running` và scheduler có thể bắt đầu target ngay → `refresh-sop` sau đó bị `only a stopped run can update its LOOP`, hoặc tệ hơn node đã chạy trên graph cũ. ⇒ Rewind và refresh phải là **một thao tác nguyên tử trong engine** dưới cùng `stateMu` + lease.

**Phạm vi.**
- In: engine rewind-then-refresh nguyên tử; tính danh sách node rewind hợp lệ + mặc định ở backend; API preview + tham số `rewindTo`; UI hộp thoại chọn node (từ nút cập nhật LOOP, từ lỗi cập nhật, và từ hộp thoại "取消运行" khi run đang bị chặn cập nhật); i18n zh/en/vi; test engine + httpapi + web.
- Out (non-goals): đổi cách routing lưu edge key (migrate `RouteDecision` sang graph mới); rollback file trong workspace về trạng thái trước node được rewind (giữ ngữ nghĩa hiện có của Retry/Reject: file không quay lui); rewind cho run có workspace đã bị thu hồi (trả lỗi, hướng dẫn "从这里重跑" trước — xem Rủi ro); rewind trong child LOOP từ parent.

**Domain model.** `Run{Status, WorkflowSnapshot, Nodes map[id]*NodeRun}`; `NodeRun{Status, RouteDecision, GateResult, ReworkCount, Attempt, Feedback, ChildRunID}`; `WorkflowDefinition{Nodes{ID, MaxReworks, RejectTo}, Edges{Source,Target,Condition}}`. Rewind candidate = node `n` trong snapshot sao cho `reset(n) = {n} ∪ descendants(snapshot, n)` phủ mọi node có `RouteDecision` (và mọi node `waiting_approval` có route value đang chờ trên nguồn có điều kiện).

**Giả định.** Graph LOOP là DAG (đã đúng với `descendants`). Node id ổn định giữa các version LOOP (refresh hiện tại cũng dựa vào điều này).

**Câu hỏi mở (đã chốt mặc định, owner có thể đổi khi review PR).**
1. Rewind có tính là một lần rework (`ReworkCount++` + kiểm `MaxReworks`)? → **Có** (AC3 yêu cầu tôn trọng giới hạn rework): giới hạn lấy theo node đang chờ duyệt (nếu có) giống `Reject`, cộng `MaxReworks` của chính target nếu target có cấu hình.
2. Sau khi rewind+refresh, run tự chạy tiếp hay dừng chờ người bấm? → **Tự chạy tiếp** (`running`) như Reject/Retry; AC1 "run chạy tiếp".

## Quyết định (2026-12-15, planner — chờ owner xác nhận qua review plan PR)

- **D-1 Thao tác nguyên tử ở engine**: mở rộng `RefreshRunSOP` thành `RefreshRunSOP(runID string, opts RefreshSOPOptions)` với `opts.RewindTo`. Loại: (a) UI gọi reject rồi refresh — race như trên; (b) reset rồi để run `waiting` và bắt người dùng bấm refresh lần hai — thêm một trạng thái treo khó hiểu, vẫn race với scheduler khi có node khác pending.
- **D-2 Backend là nguồn sự thật cho danh sách node hợp lệ** (`rewindCandidates`), UI chỉ hiển thị. Loại: tính ở client như `runNodeChoices` — trùng logic, lệch với ràng buộc `guardRoutingRoleDrift`/`MaxReworks` chỉ có ở server.
- **D-3 Contract**: thêm `GET /api/runs/{id}/refresh-sop` (preview) và body tùy chọn `{"rewindTo": "<nodeId>"}` cho `POST /api/runs/{id}/refresh-sop`; khi POST không có `rewindTo` bị chặn vì routing → lỗi `409` kèm cùng payload preview (`code`, `rewindCandidates`, `defaultRewindTo`). Không thêm endpoint riêng `/rewind` (giữ một khái niệm "cập nhật LOOP").
- **D-4 Mặc định** = candidate có `reset` nhỏ nhất (gần node đang chờ nhất); hòa thì node có `RouteDecision` mới nhất (`FinishedAt`). Với run ví dụ, mặc định là `vote-route`.
- **D-4b Giới hạn rework (owner xác nhận ở plan PR)**: rewind kiểm hai giới hạn — `MaxReworks` của node đang chờ duyệt (giống `Reject`) và `MaxReworks` của chính target (nếu có cấu hình). Nếu owner chỉ muốn một giới hạn, sửa trong D1 trước khi implement; không đổi phạm vi/Files.
- **D-5 Một Dn duy nhất** (lát dọc engine + API + UI + i18n + test, ước ~700–900 dòng). Không tách backend/UI vì không có quyết định owner chen giữa và UI không dùng được nếu thiếu contract.

## Architecture note

**Target shape (không đổi kiến trúc hiện có: UI tĩnh `web/app/*.js` + Go service).**
- `internal/engine` (domain logic, sở hữu ràng buộc):
  - `type RefreshSOPOptions struct{ RewindTo, Reason string }`.
  - `func (e *Engine) RefreshSOPPreview(runID string) (RefreshSOPPreview, error)` — read-only, không lease.
  - `type RefreshSOPPreview struct{ UpToDate bool; Blocked bool; Code string /* "", "routing_decision", "pending_route", "not_stopped", ... */; Message string; RoutedNodes []string; RewindCandidates []RewindCandidate; DefaultRewindTo string }`, `RewindCandidate{NodeID, Name string; Resets []string}`.
  - Tách các bước của `RefreshRunSOP` hiện tại thành helper thuần không I/O để preview và apply dùng chung: `refreshBlockers(r, latest) error` (các check routing/pending route/missingRouteDecision), `rewindCandidates(e, r, latest) []RewindCandidate`, `applyRewind(&r, wf, target, reason)` — **dùng chung với `Reject`** (trích phần vòng reset của `Reject` thành `resetNodesForRework(&r, reset, target, note)`; `Reject` gọi lại hàm này, hành vi không đổi).
  - Thứ tự trong apply (một lần giữ `stateMu` + lease): validate run dừng → load latest → nếu `RewindTo` ≠ "" thì validate candidate (tính trên state hiện tại) → reset trên **snapshot cũ** → chạy `refreshBlockers` trên run đã reset (bảo đảm AC2 tại server, không tin client) → kiểm target tồn tại trong latest và `workflowUpstreamSucceeded(latest, r, target)` → swap graph như cũ → event `run.rewound_for_refresh` + `run.workflow_refreshed` → `r.Status="running"` → `persistControlDecision`. Lỗi ở bất kỳ bước nào ⇒ không persist gì (run giữ nguyên).
- `internal/httpapi/runs.go`: GET preview; POST decode body tùy chọn (body rỗng vẫn hợp lệ — tương thích client cũ/MCP `runs_refresh_sop`); khi `rewindTo` có giá trị thì áp guard như reject/retry: `rejectBlockedIssueRun`, `requireRunNodeApprover` (với node đang chờ, nếu có), `prepareRunActivationWorkspace`. Lỗi chặn routing trả `apperr.Conflict` + Fields (`code`, `rewindCandidates`, `defaultRewindTo`) qua `respond` sẵn có.
- `internal/application/operations.go`: cập nhật mô tả `runs_refresh_sop` (body `rewindTo`) + thêm operation preview.
- `web/app/approvals.js`: `refreshRunSOP(runId)` → gọi preview; nếu `blocked && code==='routing_decision'` mở `afRewindRefreshDialog(run, preview)` (select node, mặc định `defaultRewindTo`, mô tả các node sẽ reset, ô lý do), xác nhận → POST `{rewindTo, reason}`. Nếu POST thường trả 409 có `rewindCandidates` → mở cùng dialog thay vì toast. Hộp thoại "取消运行" (`web/app/runs.js`) khi preview cho thấy run bị chặn cập nhật vì routing: thêm hành động phụ "回到节点并更新 LOOP" mở cùng dialog. Dialog tái dùng khung `afOpenDialog` như `afRerunFromNode`.
- i18n: chuỗi gốc zh qua `lfT(zh,en,vi)` / từ điển `web/i18n-en.js`, `web/i18n-vi.js`; lỗi engine dùng `lang.Text` như các lỗi lân cận.

**Evolution / ổn định.** Ổn định: route `POST /api/runs/{id}/refresh-sop` (body tùy chọn, tương thích ngược), chuỗi lỗi cũ vẫn chứa `routing decision` (test hiện có dựa vào). Có thể đổi về sau: thuật toán chọn mặc định; v2 có thể "remap RouteDecision" khi cạnh tương ứng không đổi giữa hai graph — preview contract đã có chỗ (`Code`) để thêm lựa chọn.

**Reuse.** Một hàm reset dùng chung cho Reject + rewind (tránh trôi ngữ nghĩa reset); `refreshBlockers` dùng chung preview/apply; dialog UI tái dùng `afOpenDialog` + markup `#rerunFromNode*` nếu phù hợp.

**Clean-code bar.** Preview không ghi state; apply là all-or-nothing; không nhân đôi rule ở client; handler mỏng (decode → guard → engine → respond); tên rõ (`rewindTo`, không `targetId` để không lẫn với reject).

**Debt policy.** Cho phép: run có workspace đã thu hồi trả lỗi rõ ràng (không tự restore) — trả nợ khi có báo cáo người dùng cần. Cấm: logic candidate ở client; refresh trên graph khi còn bất kỳ `RouteDecision` (bất biến an toàn giữ nguyên).

## Hạng mục

### Checklist
| Dn | Tiêu đề | Size | Trạng thái | Lý do (bắt buộc nếu backlog/dropped) | Lý do tách (bắt buộc nếu S) | Deps |
|---|---|---|---|---|---|---|
| D1 | Rewind-then-refresh nguyên tử: engine + API preview/`rewindTo` + dialog chọn node + i18n + test | L | done | — | — | — |
| D2 | Rewind cho run có workspace đã thu hồi (restore checkpoint rồi rewind+refresh) | M | done | — | — | D1 |
| D3 | Remap `RouteDecision` sang graph mới khi cạnh tương ứng không đổi (refresh không cần rewind) | M | todo | — | — | D1 |

### D1 — Rewind-then-refresh nguyên tử: engine + API preview/`rewindTo` + dialog chọn node + i18n + test
- **Trạng thái:** done — merge vào `main` (`7b17a056`, `898e14e1` và các fix sau).
- **Goal:** Khi cập nhật LOOP bị chặn vì quyết định routing, người dùng chọn một node phía trên (mặc định node routing gần nhất) để reset node đó + downstream rồi cập nhật lên LOOP mới nhất và chạy tiếp trên cùng run, trong một thao tác.
- **Acceptance Criteria (testable):**
  1. `GET /api/runs/{id}/refresh-sop` trả `{upToDate, blocked, code, message, routedNodes, rewindCandidates:[{nodeId,name,resets}], defaultRewindTo}`; không thay đổi run (revision không đổi).
  2. Với run dạng sự cố gốc (spec→…→vote-route[RouteDecision]→ci-gate[waiting_approval]), preview trả `code="routing_decision"`, `defaultRewindTo="vote-route"`, candidates gồm `vote-route` và các node phía trên đủ điều kiện; không gồm `ci-gate` hay node downstream của `vote-route` mà không phủ `vote-route`.
  3. `POST /refresh-sop {"rewindTo":"vote-route"}` → 200; run dùng snapshot LOOP mới nhất; `vote-route` + descendants `pending`, không còn `RouteDecision`; node upstream giữ `succeeded`, `Output`, artifact; `vote-route.ReworkCount` tăng 1; run `running`; event `run.workflow_refreshed` có ghi node rewind.
  4. Candidate chỉ gồm node mà sau reset **không còn** node nào có `RouteDecision` (hoặc route value đang chờ trên nguồn có điều kiện) ngoài phạm vi reset; POST với node không thỏa → 4xx, run không đổi (kiểm revision/state).
  5. Bị loại/từ chối: node có upstream chưa `succeeded` (theo snapshot cũ và theo LOOP mới), node không tồn tại trong LOOP mới, node vi phạm `guardRoutingRoleDrift`, hoặc vượt `MaxReworks` (của node đang chờ duyệt hoặc của chính target).
  6. `POST /refresh-sop` không body/không `rewindTo` giữ hành vi cũ; khi bị chặn routing trả 409 với `error` (vẫn chứa "routing decision") + `code`, `rewindCandidates`, `defaultRewindTo`.
  7. Run đang chạy/có node active, workspace đã thu hồi, issue đã đóng → lỗi rõ ràng, không persist.
  8. UI: bấm "更新为最新 LOOP" trên run bị chặn → dialog "Quay về node … rồi cập nhật LOOP" với select đã chọn sẵn mặc định, liệt kê node sẽ reset, có ô lý do; xác nhận → gọi POST `rewindTo`, toast thành công, làm mới run/issue/approvals. Hộp thoại "取消运行" của run bị chặn có thêm hành động mở cùng dialog (hủy run vẫn còn). Lỗi 409 từ POST thường cũng mở dialog thay vì chỉ toast.
  9. Mọi chuỗi mới có bản en và vi (`i18n_vi_check_test.go` xanh).
- **Files:**
  - `internal/engine/run_ops.go` (RefreshRunSOP mở rộng, trích helper reset dùng chung với Reject)
  - `internal/engine/refresh_rewind.go` (mới: options/preview types, `rewindCandidates`, `refreshBlockers`)
  - `internal/engine/refresh_rewind_test.go` (mới). Call site hiện có của `RefreshRunSOP(id)`: `internal/engine/lifecycle_test.go`, `workflow_routing_test.go`, `sop_sandbox_test.go`, `sop_node_test.go`, `run_ops_cases_test.go`, `ops_validation_cases_test.go`, `internal/httpapi/runs.go:537` — ưu tiên giữ wrapper `RefreshRunSOP(id)` gọi `RefreshRunSOPWith(id, RefreshSOPOptions{})` để các test này không phải sửa.
  - `internal/httpapi/runs.go` (handler POST + GET preview; đăng ký route cùng chỗ route `refresh-sop` hiện có), `internal/httpapi/runs_cases_test.go` (thêm case)
  - `internal/application/operations.go`
  - `web/app/approvals.js`, `web/app/runs.js` (dialog hủy), `web/index.html` (markup dialog; ưu tiên tái dùng khung `#rerunFromNodeFields`/`#rerunFromNodeHint` đã có, chỉ thêm phần liệt kê node sẽ reset)
  - `web/i18n-en.js`, `web/i18n-vi.js`
  - `web/refresh_sop_rewind_test.js` + `web/refresh_sop_rewind_test.go` (mới, theo mẫu các cặp `*_test.js/_test.go` hiện có)
- **Cách làm chính:**
  - Engine: `RefreshRunSOP(runID string, opts RefreshSOPOptions) error` (giữ wrapper không tham số nếu tiện cho call site cũ) + `RefreshSOPPreview(runID) (RefreshSOPPreview, error)`. Lỗi chặn routing trả `apperr.New(apperr.Conflict, ...).With("code","routing_decision").With("rewindCandidates",...).With("defaultRewindTo",...)`.
  - `rewindCandidates`: duyệt node trong snapshot theo thứ tự topo; với mỗi `n`: `reset = descendants∪{n}`; điều kiện: phủ mọi node có `RouteDecision`/pending route value; mọi node `waiting_approval` không thuộc reset không bị ảnh hưởng (giữ check hiện có); `workflowUpstreamSucceeded(snapshot, r, n)`; tồn tại trong `latest`; `guardRoutingRoleDrift(r, n)==nil`; rework budget còn. Thử áp dụng trên bản sao run rồi chạy `refreshBlockers` để chắc refresh hợp lệ (đúng AC2 kể cả `missingRouteDecision`).
  - Rework: `ReworkCount++` cho target; feedback ghi qua `recordHumanContext` (lý do người dùng).
  - HTTP: decode body tùy chọn (`ContentLength==0` hợp lệ).
- **Test cần có:**
  - Engine: (a) refresh thành công sau rewind về `vote-route`, upstream giữ output/artifact, run `running`, snapshot mới; (b) rewind về node phía trên `vote-route` cũng thành công; (c) hai node routing song song/nối tiếp — rewind chỉ phủ một → bị từ chối và không có trong candidates; (d) upstream chưa xong → từ chối; (e) vượt `MaxReworks` → từ chối; (f) target không có trong LOOP mới → từ chối; (g) preview không thay đổi revision; (h) không `rewindTo` → hành vi + thông điệp cũ (test hiện có vẫn xanh); (i) `Reject` hành vi không đổi sau khi trích helper (test Reject hiện có xanh).
  - httpapi: GET preview shape; POST 409 có fields; POST `rewindTo` thành công; body rỗng vẫn hợp lệ.
  - Web: dialog mở khi preview blocked, chọn sẵn mặc định, gửi đúng body; 409 mở dialog; chuỗi có bản en/vi.
- **Deps:** —
- **Size:** L (~700–900 dòng gồm test)
- **Lane:** backend (engine) + contract (httpapi/operations) + ui
- **Architecture fit:** logic và ràng buộc ở `internal/engine`; handler mỏng; UI chỉ hiển thị candidate do server tính; reuse hàm reset với `Reject`.
- **Ngoài phạm vi:** restore workspace đã thu hồi (D2); remap route decision không cần rewind (D3); rollback file workspace.

### D2 — Rewind cho run có workspace đã thu hồi
- **Trạng thái:** done — merge vào `main` (`3abbca71`, `500cb2a6`).
- Goal: cho phép rewind+refresh trên run terminal đã thu hồi workspace bằng cách tái dùng `restoreCheckpointBeforeExecution` như `RetryContext`. AC: preview không còn trả lỗi "workspace reclaimed"; restore xảy ra trước reset; test với checkpoint có/không. Files: `internal/engine/refresh_rewind.go`, `internal/engine/run_ops.go`, test. Deps: D1. Size M. Lane backend.

### D3 — Remap `RouteDecision` sang graph mới
- **Trạng thái:** todo — owner đã chốt tiêu chí ngày 2026-12-18 (issue-1797271904375165075).
- **Quyết định owner:**
  - Cạnh tương đương: cùng `routeEdgeKey` (`id:<edge.id>`, hoặc `index:<n>` khi không có id), cùng `source`, `target`, `when`, `condition.type` và cùng tập `condition.values` (không phân biệt thứ tự).
  - Phạm vi so khớp: toàn bộ cạnh đi ra của node routing phải tương đương một-một giữa hai version, không chỉ `RouteDecision.SelectedEdges`. Thêm hoặc bớt cạnh đi ra thì không remap.
  - Node routing đổi định nghĩa (type, agentId, script/scriptLanguage, prompt/role) thì không remap, bắt buộc rewind. Node khác đổi vẫn remap được.
  - Quyết định cũ có `EdgeKeyVersion==0` không remap. Khi remap giữ nguyên `SelectedEdges` và `RouteDecision.Values`.
  - Preview thêm `Code` `route_decision_remapped` cho trường hợp giữ quyết định; preview không bị chặn.
  - Mọi trường hợp khác rơi về rewind như D1.
- AC test: cạnh giữ nguyên (remap); cạnh đổi condition/target (rewind); thêm cạnh đi ra (rewind); node routing đổi định nghĩa (rewind); edge không có id (key `index:`).
- Goal: refresh không cần rewind khi mọi cạnh được chọn tồn tại y hệt trong LOOP mới. Files: `internal/engine/workflow_routing.go`, `internal/engine/refresh_rewind.go`, test. Deps: D1. Size M. Lane backend.

## Rủi ro & nợ kỹ thuật
- **Workspace không quay lui**: node được rewind chạy lại trên workspace đang chứa thay đổi của các node downstream (giống Reject/Retry hiện nay). Giảm thiểu: dialog nói rõ "file và thay đổi nền tảng không được hoàn tác".
- **Race với scheduler/approval song song**: giải bằng thao tác nguyên tử dưới `stateMu` + lease + revision guard của `persistControlDecision`.
- **Đổi chữ ký `RefreshRunSOP`** chạm nhiều test: giữ wrapper tương thích hoặc cập nhật call site trong cùng MR.
- **Node routing là gate Agent có child run**: reset phải hủy child run cũ như Reject (`cancelLiveChildRuns`) — dùng chung helper.
- **Quyền**: rewind là hành động ghi tương đương reject → yêu cầu quyền approver của node đang chờ (nếu có) ngoài quyền ghi project.

## Liên quan (plan/proposal/PR trước)
- Không có plan/proposal trước về refresh SOP hoặc rewind trong `docs/plans/` và `docs/proposals/` (đã kiểm `origin/main` 4ea63168). Plan liên quan gián tiếp: không.
- Code tái dùng: `Engine.Reject` (targetId), `Engine.RetryContext` ("从这里重跑"), `RefreshRunSOP`, `guardRoutingRoleDrift`, `missingRouteDecision`.
